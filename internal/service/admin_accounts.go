// Admin accounts: accounts, shops and admin-user management (T5). Every mutating method runs in s.tx, validates a reason (requireReason) and writes s.event.
package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/venkatmidhunmareedu/tazafy-backend/internal/auth"
)

// ErrSelfAction: an admin cannot disable themselves or change their own role (design doc, authorization rules).
var ErrSelfAction = fail(403, "self_action", "You can't do this to your own account.")

const minAdminPassword = 10

// AccountOps are the shared creation functions of internal/admin (which imports this package, so the HTTP layer
// passes them in). They take the caller's transaction so the activity log sees the actor.
type AccountOps struct {
	CreateStaff    func(ctx context.Context, tx pgx.Tx, phone, name, merchantID, role, password string) error
	CreateRider    func(ctx context.Context, tx pgx.Tx, phone, name, password string) error
	CreateMerchant func(ctx context.Context, tx pgx.Tx, name string) (string, error)
}

// --- authorization ---

func adminRoleTx(ctx context.Context, tx pgx.Tx, uid string) (string, error) {
	var role string
	err := tx.QueryRow(ctx, `select role from platform_admins where user_id = $1`, uid).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// lockOwners locks every active owner row (blocked owners do not count), in id order so concurrent callers queue
// instead of deadlocking, and returns their ids. Call it first in any operation that can reduce the active owners:
// the second caller then sees the first one's committed result.
func lockOwners(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `select pa.user_id::text from platform_admins pa join users u on u.id = pa.user_id
		where pa.role = 'owner' and u.blocked_at is null order by pa.user_id for update of pa`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func notLastOwner(owners []string, target string) error {
	if len(owners) <= 1 && slices.Contains(owners, target) {
		return ErrLastOwner
	}
	return nil
}

// checkTarget applies the authorization matrix to an action on target by the actor in ctx: the actor must still be an
// admin; nobody may act on themselves unless selfOK; only owners may act on another admin or owner. Returns the
// actor's admin role.
func checkTarget(ctx context.Context, tx pgx.Tx, target string, selfOK bool) (string, error) {
	actorID := actorOf(ctx).id
	ar, err := adminRoleTx(ctx, tx, actorID)
	if err != nil {
		return "", err
	}
	if ar == "" {
		return "", ErrNotAdmin
	}
	self := actorID == target
	if self && !selfOK {
		return "", ErrSelfAction
	}
	if !self {
		tr, err := adminRoleTx(ctx, tx, target)
		if err != nil {
			return "", err
		}
		if tr != "" && ar != "owner" {
			return "", ErrOwnerOnly
		}
	}
	return ar, nil
}

func requireOwnerTx(ctx context.Context, tx pgx.Tx) error {
	ar, err := adminRoleTx(ctx, tx, actorOf(ctx).id)
	if err != nil {
		return err
	}
	if ar == "" {
		return ErrNotAdmin
	}
	if ar != "owner" {
		return ErrOwnerOnly
	}
	return nil
}

func optReason(reason string) (string, error) {
	if _, n := trimLen(reason); n == 0 {
		return "", nil
	}
	return RequireReason(reason)
}

type userRow struct {
	Name, Phone string
	Blocked     bool
}

func userForUpdate(ctx context.Context, tx pgx.Tx, id string) (userRow, error) {
	var u userRow
	err := tx.QueryRow(ctx, `select name, phone, blocked_at is not null from users where id = $1 for update`, id).Scan(&u.Name, &u.Phone, &u.Blocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, errMissing
	}
	return u, err
}

func revokeRefresh(ctx context.Context, tx pgx.Tx, uid string) error {
	_, err := tx.Exec(ctx, `update refresh_tokens set revoked_at = now() where user_id = $1 and revoked_at is null`, uid)
	return err
}

// --- listing ---

type AccountRole struct {
	Type         string `json:"type"` // staff | rider | admin | customer
	Role         string `json:"role,omitempty"`
	MerchantID   string `json:"merchant_id,omitempty"`
	MerchantName string `json:"merchant_name,omitempty"`
	RiderID      string `json:"rider_id,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"` // rider access removed
}

type AccountItem struct {
	UserID     string        `json:"user_id"`
	Name       string        `json:"name"`
	Phone      string        `json:"phone"` // masked
	Disabled   bool          `json:"disabled"`
	Roles      []AccountRole `json:"roles"`
	LastActive *time.Time    `json:"last_active"`
}

type AccountCounts struct {
	All      int `json:"all"`
	Staff    int `json:"staff"`
	Rider    int `json:"rider"`
	Admin    int `json:"admin"`
	Customer int `json:"customer"`
}

type AccountPage struct {
	Items      []AccountItem `json:"items"`
	Counts     AccountCounts `json:"counts"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

const accountBase = `select u.id::text as id, u.name, u.phone, u.blocked_at, u.created_at,
	exists(select 1 from merchant_members where user_id = u.id) as staff,
	exists(select 1 from riders where user_id = u.id) as rider,
	exists(select 1 from platform_admins where user_id = u.id) as adm
	from users u where ($1::text = '' or strpos(lower(u.name), lower($1)) > 0 or strpos(u.phone, $1) > 0)`

// customer: anyone who ordered or has a shop trust row, or holds no other role.
const accountFlags = `select b.*, (b.staff = false and b.rider = false and b.adm = false)
	or exists(select 1 from orders where customer_id = b.id::uuid) or exists(select 1 from merchant_customers where user_id = b.id::uuid) as customer from b`

type accountCursor struct{ N, ID string }

func (s *Service) AdminAccounts(ctx context.Context, typ, q, cursor string, limit int) (*AccountPage, error) {
	if !slices.Contains([]string{"", "staff", "rider", "admin", "customer"}, typ) {
		return nil, invalid("type must be staff, rider, admin or customer.")
	}
	var cur accountCursor
	if cursor != "" {
		if err := DecodeCursor(cursor, &cur); err != nil {
			return nil, err
		}
	}
	var pg AccountPage
	err := s.Pool.QueryRow(ctx, `with b as (`+accountBase+`), f as (`+accountFlags+`)
		select count(*), count(*) filter (where staff), count(*) filter (where rider), count(*) filter (where adm), count(*) filter (where customer) from f`, q).
		Scan(&pg.Counts.All, &pg.Counts.Staff, &pg.Counts.Rider, &pg.Counts.Admin, &pg.Counts.Customer)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `with b as (`+accountBase+`), f as (`+accountFlags+`)
		select id, name, phone, blocked_at is not null, staff, rider, adm, customer,
			(select max(at) from activity_log where actor_user_id = f.id::uuid), lower(name)
		from f where case $2::text when '' then true when 'staff' then staff when 'rider' then rider when 'admin' then adm else customer end
			and ($3::text = '' or (lower(name), id) > ($3, $4))
		order by lower(name), id limit $5`, q, typ, cur.N, cur.ID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pg.Items = []AccountItem{}
	flags := map[string][4]bool{}
	var lnames []string
	for rows.Next() {
		var it AccountItem
		var phone string
		var f [4]bool
		var ln string
		if err := rows.Scan(&it.UserID, &it.Name, &phone, &it.Disabled, &f[0], &f[1], &f[2], &f[3], &it.LastActive, &ln); err != nil {
			return nil, err
		}
		it.Phone = MaskPhone(phone)
		it.Roles = []AccountRole{}
		flags[it.UserID] = f
		lnames = append(lnames, ln)
		pg.Items = append(pg.Items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pg.Items) > limit {
		pg.Items = pg.Items[:limit]
		last := pg.Items[limit-1]
		pg.NextCursor = EncodeCursor(accountCursor{N: lnames[limit-1], ID: last.UserID})
	}
	ids := make([]string, len(pg.Items))
	for i, it := range pg.Items {
		ids[i] = it.UserID
	}
	roles, err := s.rolesFor(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range pg.Items {
		pg.Items[i].Roles = roles[pg.Items[i].UserID]
		if pg.Items[i].Roles == nil {
			pg.Items[i].Roles = []AccountRole{}
		}
		if flags[pg.Items[i].UserID][3] {
			pg.Items[i].Roles = append(pg.Items[i].Roles, AccountRole{Type: "customer"})
		}
	}
	return &pg, nil
}

// rolesFor loads staff, rider and admin roles for the given users.
func (s *Service) rolesFor(ctx context.Context, ids []string) (map[string][]AccountRole, error) {
	out := map[string][]AccountRole{}
	rows, err := s.Pool.Query(ctx, `select mm.user_id::text, 'staff', mm.role, m.id::text, m.name, '', false from merchant_members mm join merchants m on m.id = mm.merchant_id where mm.user_id = any($1::uuid[])
		union all select r.user_id::text, 'rider', '', '', '', r.id::text, r.disabled_at is not null from riders r where r.user_id = any($1::uuid[])
		union all select user_id::text, 'admin', role, '', '', '', false from platform_admins where user_id = any($1::uuid[])
		order by 1, 2, 5`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var uid string
		var r AccountRole
		if err := rows.Scan(&uid, &r.Type, &r.Role, &r.MerchantID, &r.MerchantName, &r.RiderID, &r.Disabled); err != nil {
			return nil, err
		}
		out[uid] = append(out[uid], r)
	}
	return out, rows.Err()
}

type AccountDetail struct {
	UserID     string           `json:"user_id"`
	Name       string           `json:"name"`
	Phone      string           `json:"phone"`
	Disabled   *AccountDisabled `json:"disabled"` // null unless the whole account is disabled; rider access removal is rider.access
	DisabledAt *time.Time       `json:"disabled_at"`
	CreatedAt  time.Time        `json:"created_at"`
	LastActive *time.Time       `json:"last_active"`
	SignIn     []string         `json:"sign_in"`
	Roles      []AccountRole    `json:"roles"`
	OrderCount int              `json:"order_count"`
	Rider      *AccountRider    `json:"rider,omitempty"` // present when the person is a rider
}

// AccountDisabled says when, by whom and why the account was disabled (from the latest account.disabled event; by and
// reason are null when it was done outside the app).
type AccountDisabled struct {
	At     time.Time  `json:"at"`
	By     *PersonRef `json:"by"`
	Reason *string    `json:"reason"`
}

type PersonRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AccountRider is the rider profile in an account detail. DisabledBy comes from the latest rider.access_changed event
// (null when access is on, or the change predates the activity log).
type AccountRider struct {
	RiderID    string     `json:"rider_id"`
	Access     string     `json:"access"` // on | removed (rider access only; the account itself may still be fine)
	IsOnline   bool       `json:"is_online"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	DisabledAt *time.Time `json:"disabled_at"`
	DisabledBy *PersonRef `json:"disabled_by"`
}

func (s *Service) AdminAccount(ctx context.Context, id string) (*AccountDetail, error) {
	d := AccountDetail{UserID: id, SignIn: []string{}}
	err := s.Pool.QueryRow(ctx, `select u.name, u.phone, u.blocked_at, u.created_at, (select max(at) from activity_log where actor_user_id = u.id),
		(select count(*) from orders where customer_id = u.id) from users u where u.id = $1`, id).
		Scan(&d.Name, &d.Phone, &d.DisabledAt, &d.CreatedAt, &d.LastActive, &d.OrderCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMissing
	}
	if err != nil {
		return nil, err
	}
	if d.DisabledAt != nil {
		d.Disabled = &AccountDisabled{At: *d.DisabledAt}
		var by, name, reason *string
		err = s.Pool.QueryRow(ctx, `select a.actor_user_id::text, u.name, a.meta ->> 'reason' from activity_log a left join users u on u.id = a.actor_user_id
			where a.action = 'account.disabled' and a.entity_id = $1 order by a.id desc limit 1`, id).Scan(&by, &name, &reason)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			d.Disabled.Reason = reason
			if by != nil && name != nil {
				d.Disabled.By = &PersonRef{ID: *by, Name: *name}
			}
		}
	}
	rows, err := s.Pool.Query(ctx, `select provider from auth_identities where user_id = $1 order by provider`, id)
	if err != nil {
		return nil, err
	}
	if d.SignIn, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, err
	}
	roles, err := s.rolesFor(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	d.Roles = roles[id]
	if d.Roles == nil {
		d.Roles = []AccountRole{}
	}
	var rd AccountRider
	err = s.Pool.QueryRow(ctx, `select id::text, is_online, last_seen_at, disabled_at from riders where user_id = $1`, id).Scan(&rd.RiderID, &rd.IsOnline, &rd.LastSeenAt, &rd.DisabledAt)
	switch {
	case err == nil:
		rd.Access = "on"
		if rd.DisabledAt != nil {
			rd.Access = "removed"
			var by PersonRef
			err = s.Pool.QueryRow(ctx, `select a.actor_user_id::text, u.name from activity_log a join users u on u.id = a.actor_user_id
				where a.action = 'rider.access_changed' and a.entity_id = $1 and a.meta ->> 'enabled' = 'false' and a.actor_user_id is not null
				order by a.id desc limit 1`, rd.RiderID).Scan(&by.ID, &by.Name)
			if err == nil {
				rd.DisabledBy = &by
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		d.Rider = &rd
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	var cust bool
	if err := s.Pool.QueryRow(ctx, `select $2 or exists(select 1 from merchant_customers where user_id = $1) or not $3`, id, d.OrderCount > 0, len(d.Roles) > 0).Scan(&cust); err != nil {
		return nil, err
	}
	if cust {
		d.Roles = append(d.Roles, AccountRole{Type: "customer"})
	}
	return &d, nil
}

// --- creating ---

type CreateAccountIn struct {
	Type       string `json:"type"` // staff | rider | admin
	Name       string `json:"name"`
	Phone      string `json:"phone"`
	Password   string `json:"password"`
	MerchantID string `json:"merchant_id"`
	Role       string `json:"role"` // staff: owner | staff; admin: owner | admin
}

type CreateAccountOut struct {
	UserID       string `json:"user_id"`
	Name         string `json:"name"`          // the stored name: an existing person keeps theirs, whatever was typed
	Existing     bool   `json:"existing"`      // the phone already belonged to a person; the role was added to them
	PasswordKept bool   `json:"password_kept"` // they already had a password, which was left alone
}

func validateNew(name, phone, password string) error {
	if !phoneRe.MatchString(phone) {
		return invalid("phone must be a 10-digit Indian mobile number.")
	}
	if n, l := trimLen(name); n == "" || l > 100 {
		return invalid("name must be 1 to 100 characters.")
	}
	if len(password) < minAdminPassword {
		return invalid(fmt.Sprintf("password must be at least %d characters.", minAdminPassword))
	}
	return nil
}

// personByPhone returns the user with this phone (if any) and whether they already have a password.
func personByPhone(ctx context.Context, tx pgx.Tx, phone string) (id string, found, hasPassword bool, err error) {
	err = tx.QueryRow(ctx, `select id::text, exists(select 1 from auth_identities where user_id = users.id and provider = 'password') from users where phone = $1`, phone).Scan(&id, &hasPassword)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	return id, err == nil, hasPassword, err
}

func (s *Service) AdminCreateAccount(ctx context.Context, ops AccountOps, in CreateAccountIn) (*CreateAccountOut, error) {
	if !slices.Contains([]string{"staff", "rider", "admin"}, in.Type) {
		return nil, invalid("type must be staff, rider or admin.")
	}
	if err := validateNew(in.Name, in.Phone, in.Password); err != nil {
		return nil, err
	}
	in.Name, _ = trimLen(in.Name)
	var out CreateAccountOut
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if in.Type == "admin" {
			if err := requireOwnerTx(ctx, tx); err != nil {
				return err
			}
			role := in.Role
			if role == "" {
				role = "admin"
			}
			id, existing, kept, err := s.addAdminTx(ctx, tx, "", in.Name, in.Phone, in.Password, role)
			out = CreateAccountOut{UserID: id, Existing: existing, PasswordKept: kept}
			if err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select name from users where id = $1`, id).Scan(&out.Name)
		}
		id, found, hasPw, err := personByPhone(ctx, tx, in.Phone)
		if err != nil {
			return err
		}
		if found {
			if _, err := checkTarget(ctx, tx, id, true); err != nil {
				return err
			}
		} else if ar, err := adminRoleTx(ctx, tx, actorOf(ctx).id); err != nil || ar == "" {
			return cmpErr(err, ErrNotAdmin)
		}
		var role string
		switch in.Type {
		case "staff":
			if in.Role != "owner" && in.Role != "staff" {
				return invalid("role must be owner or staff.")
			}
			var ok bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from merchants where id::text = $1)`, in.MerchantID).Scan(&ok); err != nil || !ok {
				return cmpErr(err, invalid("unknown shop."))
			}
			if found {
				var has bool
				if err := tx.QueryRow(ctx, `select exists(select 1 from merchant_members where user_id = $1 and merchant_id = $2)`, id, in.MerchantID).Scan(&has); err != nil {
					return err
				}
				if has {
					return ErrPhoneHasRole
				}
			}
			role = in.Role
			if err := ops.CreateStaff(ctx, tx, in.Phone, in.Name, in.MerchantID, in.Role, in.Password); err != nil {
				return err
			}
		case "rider":
			if found {
				var has bool
				if err := tx.QueryRow(ctx, `select exists(select 1 from riders where user_id = $1)`, id).Scan(&has); err != nil {
					return err
				}
				if has {
					return ErrPhoneHasRole
				}
			}
			if err := ops.CreateRider(ctx, tx, in.Phone, in.Name, in.Password); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `select id::text from users where phone = $1`, in.Phone).Scan(&id); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `select name from users where id = $1`, id).Scan(&name); err != nil {
			return err
		}
		out = CreateAccountOut{UserID: id, Name: name, Existing: found, PasswordKept: found && hasPw}
		_, err = s.event(ctx, tx, Event{Action: "account.created", EntityType: "user", EntityID: id, MerchantID: in.MerchantID,
			Summary: createdSummary(in.Type, name, found),
			Meta:    map[string]any{"type": in.Type, "role": role, "existing": found, "password_kept": out.PasswordKept}})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// createdSummary: "Admin created a staff account for X", or, when the phone already belonged to someone, "added the staff role".
func createdSummary(typ, name string, existing bool) string {
	if existing {
		return fmt.Sprintf("{actor} added the %s role to %s", typ, name)
	}
	return fmt.Sprintf("{actor} created a %s account for %s", typ, name)
}

func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// ensureUserTx finds or creates the user and adds a password identity only when they have none.
func ensureUserTx(ctx context.Context, tx pgx.Tx, phone, name, password string) (id string, existing, kept bool, err error) {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", false, false, err
	}
	id, existing, kept, err = personByPhone(ctx, tx, phone)
	if err != nil {
		return "", false, false, err
	}
	if !existing {
		if err = tx.QueryRow(ctx, `insert into users (phone, name) values ($1, $2) returning id::text`, phone, name).Scan(&id); err != nil {
			return "", false, false, err
		}
	}
	if !kept {
		_, err = tx.Exec(ctx, `insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', $2, $3)
			on conflict (provider, subject) do nothing`, id, phone, hash)
	}
	return id, existing, kept, err
}

// addAdminTx makes a person (existing user_id, or phone + name + password) a platform admin. Caller checked the actor is an owner.
func (s *Service) addAdminTx(ctx context.Context, tx pgx.Tx, userID, name, phone, password, role string) (id string, existing, kept bool, err error) {
	if role != "admin" && role != "owner" {
		return "", false, false, invalid("role must be admin or owner.")
	}
	if userID != "" {
		u, err := userForUpdate(ctx, tx, userID)
		if err != nil {
			return "", false, false, err
		}
		id, existing, name = userID, true, u.Name
	} else {
		if id, existing, kept, err = ensureUserTx(ctx, tx, phone, name, password); err != nil {
			return "", false, false, err
		}
	}
	var has bool
	if err = tx.QueryRow(ctx, `select exists(select 1 from platform_admins where user_id = $1)`, id).Scan(&has); err != nil {
		return "", false, false, err
	}
	if has {
		return "", false, false, ErrPhoneHasRole
	}
	if _, err = tx.Exec(ctx, `insert into platform_admins (user_id, role, created_by) values ($1, $2, $3)`, id, role, actorOf(ctx).id); err != nil {
		return "", false, false, err
	}
	if err = tx.QueryRow(ctx, `select name from users where id = $1`, id).Scan(&name); err != nil {
		return "", false, false, err
	}
	_, err = s.event(ctx, tx, Event{Action: "admin.added", EntityType: "platform_admin", EntityID: id,
		Summary: fmt.Sprintf("{actor} made %s an %s", name, role), Meta: map[string]any{"role": role, "existing": existing, "password_kept": kept}})
	return id, existing, kept, err
}

// --- changing accounts ---

// AdminSetDisabled blocks (disable) or unblocks a whole person. Disabling revokes their refresh tokens, so they are
// cut off on their next request in every app (requireUser rejects blocked users).
func (s *Service) AdminSetDisabled(ctx context.Context, target string, disable bool, reason string) error {
	reason, err := RequireReason(reason)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		var owners []string
		if disable {
			if owners, err = lockOwners(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := checkTarget(ctx, tx, target, false); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		if u.Blocked == disable {
			return ErrInvalidTransition
		}
		if disable {
			if err := notLastOwner(owners, target); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update users set blocked_at = case when $2 then now() end where id = $1`, target, disable); err != nil {
			return err
		}
		action, verb := "account.enabled", "enabled"
		if disable {
			action, verb = "account.disabled", "disabled"
			if err := revokeRefresh(ctx, tx, target); err != nil {
				return err
			}
			if err := s.RemoveAllAdminPushTokens(ctx, tx, target); err != nil {
				return err
			}
		}
		labels, err := roleLabels(ctx, tx, target)
		if err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: action, EntityType: "user", EntityID: target, Reason: reason,
			Summary: fmt.Sprintf("{actor} %s %s's account", verb, u.Name), Meta: map[string]any{"roles": labels}})
		return err
	})
}

func roleLabels(ctx context.Context, tx pgx.Tx, uid string) ([]string, error) {
	rows, err := tx.Query(ctx, `select 'staff at ' || m.name from merchant_members mm join merchants m on m.id = mm.merchant_id where mm.user_id = $1
		union all select 'rider' from riders where user_id = $1
		union all select 'platform ' || role from platform_admins where user_id = $1 order by 1`, uid)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if out == nil {
		out = []string{}
	}
	return out, err
}

// AdminResetPassword sets another person's password and signs them out everywhere. The reason is optional.
func (s *Service) AdminResetPassword(ctx context.Context, target, password, reason string) error {
	reason, err := optReason(reason)
	if err != nil {
		return err
	}
	if len(password) < minAdminPassword {
		return invalid(fmt.Sprintf("password must be at least %d characters.", minAdminPassword))
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := checkTarget(ctx, tx, target, false); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		if err := setPassword(ctx, tx, target, u.Phone, hash); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "account.password_reset", EntityType: "user", EntityID: target, Reason: reason,
			Summary: fmt.Sprintf("{actor} reset %s's password", u.Name)})
		return err
	})
}

func setPassword(ctx context.Context, tx pgx.Tx, uid, phone, hash string) error {
	if _, err := tx.Exec(ctx, `insert into auth_identities (user_id, provider, subject, secret_hash) values ($1, 'password', $2, $3)
		on conflict (provider, subject) do update set secret_hash = excluded.secret_hash`, uid, phone, hash); err != nil {
		return err
	}
	return revokeRefresh(ctx, tx, uid)
}

// AdminChangeOwnPassword is POST /me/password: the admin proves the current password first.
func (s *Service) AdminChangeOwnPassword(ctx context.Context, current, next string) error {
	if len(next) < minAdminPassword {
		return invalid(fmt.Sprintf("password must be at least %d characters.", minAdminPassword))
	}
	hash, err := auth.HashPassword(next)
	if err != nil {
		return err
	}
	me := actorOf(ctx).id
	return s.tx(ctx, func(tx pgx.Tx) error {
		if ar, err := adminRoleTx(ctx, tx, me); err != nil || ar == "" {
			return cmpErr(err, ErrNotAdmin)
		}
		u, err := userForUpdate(ctx, tx, me)
		if err != nil {
			return err
		}
		var old *string
		err = tx.QueryRow(ctx, `select secret_hash from auth_identities where user_id = $1 and provider = 'password'`, me).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && old == nil) || (err == nil && !auth.CheckPassword(current, *old)) {
			return fail(422, "wrong_password", "Your current password is incorrect.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update auth_identities set secret_hash = $2 where user_id = $1 and provider = 'password'`, me, hash); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "account.password_reset", EntityType: "user", EntityID: me,
			Summary: fmt.Sprintf("%s changed their own password", u.Name), Meta: map[string]any{"self": true}})
		return err
	})
}

// AdminSetMembership adds a person to a shop or changes their role there.
func (s *Service) AdminSetMembership(ctx context.Context, target, merchant, role, reason string) error {
	reason, err := optReason(reason)
	if err != nil {
		return err
	}
	if role != "owner" && role != "staff" {
		return invalid("role must be owner or staff.")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := checkTarget(ctx, tx, target, false); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		var shop string
		if err := tx.QueryRow(ctx, `select name from merchants where id::text = $1`, merchant).Scan(&shop); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return invalid("unknown shop.")
			}
			return err
		}
		var from *string
		err = tx.QueryRow(ctx, `select role from merchant_members where user_id = $1 and merchant_id = $2`, target, merchant).Scan(&from)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if from != nil && *from == role {
			return ErrInvalidTransition
		}
		if _, err := tx.Exec(ctx, `insert into merchant_members (user_id, merchant_id, role) values ($1, $2, $3)
			on conflict (user_id, merchant_id) do update set role = excluded.role`, target, merchant, role); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "account.role_changed", EntityType: "user", EntityID: target, MerchantID: merchant, Reason: reason,
			Summary: fmt.Sprintf("{actor} made %s %s at %s", u.Name, role, shop), Meta: map[string]any{"merchant_id": merchant, "from": from, "to": role}})
		return err
	})
}

// AdminRemoveMembership removes the person from one shop and leaves every other role alone.
func (s *Service) AdminRemoveMembership(ctx context.Context, target, merchant, reason string) error {
	reason, err := optReason(reason)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := checkTarget(ctx, tx, target, false); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		var shop, role string
		err = tx.QueryRow(ctx, `delete from merchant_members mm using merchants m where mm.user_id = $1 and mm.merchant_id::text = $2 and m.id = mm.merchant_id
			returning m.name, mm.role`, target, merchant).Scan(&shop, &role)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "membership.removed", EntityType: "user", EntityID: target, MerchantID: merchant, Reason: reason,
			Summary: fmt.Sprintf("{actor} removed %s from %s", u.Name, shop), Meta: map[string]any{"merchant_id": merchant, "role": role}})
		return err
	})
}

// AdminSetRiderAccess turns a person's rider access on or off (riders.disabled_at); their other roles are untouched.
func (s *Service) AdminSetRiderAccess(ctx context.Context, target string, enabled bool, reason string) error {
	reason, err := RequireReason(reason)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := checkTarget(ctx, tx, target, false); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		var rid string
		var off bool
		err = tx.QueryRow(ctx, `select id::text, disabled_at is not null from riders where user_id = $1 for update`, target).Scan(&rid, &off)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		if off == !enabled {
			return ErrInvalidTransition
		}
		if _, err := tx.Exec(ctx, `update riders set disabled_at = case when $2 then null else now() end, is_online = is_online and $2 where id = $1`, rid, enabled); err != nil {
			return err
		}
		word := "{actor} removed rider access of"
		if enabled {
			word = "{actor} restored rider access of"
		}
		_, err = s.event(ctx, tx, Event{Action: "rider.access_changed", EntityType: "rider", EntityID: rid, Reason: reason,
			Summary: word + " " + u.Name, Meta: map[string]any{"user_id": target, "enabled": enabled}})
		return err
	})
}

// --- admins (owner only) ---

type AdminItem struct {
	UserID     string     `json:"user_id"`
	Name       string     `json:"name"`
	Phone      string     `json:"phone"` // masked
	Role       string     `json:"role"`
	Disabled   bool       `json:"disabled"`
	AddedBy    *string    `json:"added_by"`
	CreatedAt  time.Time  `json:"created_at"`
	LastActive *time.Time `json:"last_active"`
}

func (s *Service) AdminAdmins(ctx context.Context) ([]AdminItem, error) {
	rows, err := s.Pool.Query(ctx, `select pa.user_id::text, u.name, u.phone, pa.role, u.blocked_at is not null, cb.name, pa.created_at,
		(select max(at) from activity_log where actor_user_id = pa.user_id)
		from platform_admins pa join users u on u.id = pa.user_id left join users cb on cb.id = pa.created_by order by pa.created_at, pa.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdminItem{}
	for rows.Next() {
		var a AdminItem
		if err := rows.Scan(&a.UserID, &a.Name, &a.Phone, &a.Role, &a.Disabled, &a.AddedBy, &a.CreatedAt, &a.LastActive); err != nil {
			return nil, err
		}
		a.Phone = MaskPhone(a.Phone)
		out = append(out, a)
	}
	return out, rows.Err()
}

type AddAdminIn struct {
	UserID   string `json:"user_id"` // an existing person, or phone + name + password for a new/existing phone
	Name     string `json:"name"`
	Phone    string `json:"phone"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func (s *Service) AdminAddAdmin(ctx context.Context, in AddAdminIn) (*CreateAccountOut, error) {
	if in.Role == "" {
		in.Role = "admin"
	}
	if in.UserID == "" {
		if err := validateNew(in.Name, in.Phone, in.Password); err != nil {
			return nil, err
		}
		in.Name, _ = trimLen(in.Name)
	}
	var out CreateAccountOut
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if err := requireOwnerTx(ctx, tx); err != nil {
			return err
		}
		id, existing, kept, err := s.addAdminTx(ctx, tx, in.UserID, in.Name, in.Phone, in.Password, in.Role)
		out = CreateAccountOut{UserID: id, Existing: existing, PasswordKept: kept}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// AdminSetAdminRole promotes or demotes another admin. Nobody changes their own role.
func (s *Service) AdminSetAdminRole(ctx context.Context, target, role, reason string) error {
	reason, err := optReason(reason)
	if err != nil {
		return err
	}
	if role != "admin" && role != "owner" {
		return invalid("role must be admin or owner.")
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		owners, err := lockOwners(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireOwnerTx(ctx, tx); err != nil {
			return err
		}
		if actorOf(ctx).id == target {
			return ErrSelfAction
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		from, err := adminRoleTx(ctx, tx, target)
		if err != nil {
			return err
		}
		if from == "" {
			return errMissing
		}
		if from == role {
			return ErrInvalidTransition
		}
		if role == "admin" {
			if err := notLastOwner(owners, target); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update platform_admins set role = $2 where user_id = $1`, target, role); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "admin.role_changed", EntityType: "platform_admin", EntityID: target, Reason: reason,
			Summary: fmt.Sprintf("{actor} made %s %s (was %s)", u.Name, role, from), Meta: map[string]any{"from": from, "to": role}})
		return err
	})
}

// AdminRemoveAdmin removes admin access only; the person's other roles stay. An owner may remove themselves unless
// they are the last active owner.
func (s *Service) AdminRemoveAdmin(ctx context.Context, target, reason string) error {
	reason, err := optReason(reason)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		owners, err := lockOwners(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireOwnerTx(ctx, tx); err != nil {
			return err
		}
		u, err := userForUpdate(ctx, tx, target)
		if err != nil {
			return err
		}
		var role string
		err = tx.QueryRow(ctx, `select role from platform_admins where user_id = $1 for update`, target).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return err
		}
		if err := notLastOwner(owners, target); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from platform_admins where user_id = $1`, target); err != nil {
			return err
		}
		if err := s.RemoveAllAdminPushTokens(ctx, tx, target); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "admin.removed", EntityType: "platform_admin", EntityID: target, Reason: reason,
			Summary: fmt.Sprintf("{actor} removed admin access of %s", u.Name), Meta: map[string]any{"role": role}})
		return err
	})
}
