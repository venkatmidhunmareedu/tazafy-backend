// Read-time display fields of activity entries: role label, entity label, and the readable summary plus changed fields
// of change rows. Shared by the feed, the entry detail and the order timeline, so one row reads the same everywhere.
package service

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/uuid"
)

// FieldChange is one column of a change row whose value really changed.
type FieldChange struct {
	Field  string `json:"field"`
	Label  string `json:"label"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

var actorRoleLabels = map[string]string{
	"platform_owner": "platform owner", "admin": "admin", "shop_owner": "shop owner", "shop_staff": "shop staff",
	"rider": "rider", "customer": "customer", "system": "system",
}

// ActorRoleLabel is the human role of the actor; rows with no app user are "system".
func ActorRoleLabel(role *string) string {
	if role == nil {
		return "system"
	}
	if l, ok := actorRoleLabels[*role]; ok {
		return l
	}
	return strings.ReplaceAll(*role, "_", " ")
}

var fieldLabels = map[string]string{
	"status": "Status", "blocked_at": "Blocked at", "rider_id": "Rider", "name": "Name", "phone": "Phone", "is_open": "Taking orders",
	"is_active": "Active", "is_online": "Online", "stock_qty": "Stock", "price": "Price", "total_amount": "Total", "merchant_id": "Shop",
	"customer_id": "Customer", "user_id": "Person", "order_id": "Order", "cancel_reason": "Cancel reason", "failure_reason": "Failure reason",
	"override_reason": "Override reason", "cod_amount": "Cash to collect", "cod_cap_unknown": "Cash limit (new customers)",
	"min_order_amount": "Minimum order", "disabled_at": "Access removed at", "trust_level": "Trust", "strikes": "Strikes",
	"trusted_at": "Trusted at", "role": "Role", "address": "Address", "category": "Category", "categories": "Category", "quantity": "Quantity", "assigned_at": "Assigned at",
	"accepted_at": "Accepted at", "declined_at": "Declined at", "picked_up_at": "Picked up at", "arrived_at": "Arrived at",
	"delivered_at": "Delivered at", "failed_at": "Failed at", "cancelled_at": "Cancelled at", "packing_at": "Packing at", "ready_at": "Ready at",
	"cod_collected_at": "Cash collected at", "created_at": "Created at", "customer_name": "Customer name", "note": "Note", "customer_phone": "Customer phone",
	"lat": "Shop latitude", "lng": "Shop longitude", "delivery_per_km": "Delivery fee per km", "delivery_base_fee": "Delivery base fee",
	"delivery_free_km": "Free delivery distance", "delivery_max_km": "Furthest delivery", "road_factor": "Backup multiplier",
}

func fieldLabel(f string) string {
	if l, ok := fieldLabels[f]; ok {
		return l
	}
	f = strings.ReplaceAll(strings.TrimSuffix(f, "_id"), "_", " ")
	if f == "" {
		return f
	}
	return strings.ToUpper(f[:1]) + f[1:]
}

// noiseField: bookkeeping columns that carry no meaning for a reader.
func noiseField(f string) bool { return f == "updated_at" || strings.HasSuffix(f, "_updated_at") }

// entityNouns introduce the label: "Order #TZ-13", "Account QA Staff", "Delivery of #TZ-13".
var entityNouns = map[string]string{
	"order": "Order", "delivery": "Delivery of", "user": "Account", "merchant": "Shop", "platform_admin": "Admin", "rider": "Rider",
	"merchant_member": "Shop staff", "merchant_customer": "Customer", "product": "Product", "order_item": "Item of",
	"address": "Address", "auth_identity": "Sign-in of",
}

// labelWants collects what to look up (kind -> ids) and holds the answers.
type labelWants struct{ want, got map[string]map[string]string }

func newLabelWants() *labelWants {
	return &labelWants{want: map[string]map[string]string{}, got: map[string]map[string]string{}}
}

func (w *labelWants) add(kind, id string) {
	if _, err := uuid.Parse(id); err != nil {
		return
	}
	if w.want[kind] == nil {
		w.want[kind] = map[string]string{}
	}
	w.want[kind][id] = ""
}

func (w *labelWants) label(kind, id string) *string {
	if v, ok := w.got[kind][id]; ok && v != "" {
		return &v
	}
	return nil
}

// lookups: kind -> query returning id, label for ids = any($1::uuid[]).
var labelQueries = map[string]string{
	"order":    `select id::text, '#TZ-' || order_number from orders where id = any($1::uuid[])`,
	"delivery": `select d.id::text, '#TZ-' || o.order_number from deliveries d join orders o on o.id = d.order_id where d.id = any($1::uuid[])`,
	"user":     `select id::text, name from users where id = any($1::uuid[])`,
	"merchant": `select id::text, name from merchants where id = any($1::uuid[])`,
	"product":  `select id::text, name from products where id = any($1::uuid[])`,
	"category": `select id::text, name from categories where id = any($1::uuid[])`,
	"rider":    `select r.id::text, u.name from riders r join users u on u.id = r.user_id where r.id = any($1::uuid[])`,
	"identity": `select i.id::text, u.name from auth_identities i join users u on u.id = i.user_id where i.id = any($1::uuid[])`,
}

func (s *Service) resolveLabels(ctx context.Context, w *labelWants) error {
	for kind, ids := range w.want {
		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		rows, err := s.Pool.Query(ctx, labelQueries[kind], list)
		if err != nil {
			return err
		}
		w.got[kind] = map[string]string{}
		for rows.Next() {
			var id, l string
			if err := rows.Scan(&id, &l); err != nil {
				rows.Close()
				return err
			}
			w.got[kind][id] = l
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// lookupKind maps an entity (type, id) to the labelQueries kind and the id to look up there.
func lookupKind(e *ActivityEntry) (kind, id string) {
	if e.EntityType == nil || e.EntityID == nil {
		return "", ""
	}
	id = *e.EntityID
	switch *e.EntityType {
	case "order", "delivery", "user", "merchant", "product", "rider", "category":
		return *e.EntityType, id
	case "categories": // change rows are named after their table
		return "category", id
	case "platform_admin":
		return "user", id
	case "merchant_member", "merchant_customer":
		if _, u, ok := strings.Cut(id, ":"); ok {
			return "user", u
		}
	case "auth_identity":
		return "identity", id
	case "order_item":
		if oid, ok := rowString(e, "order_id"); ok {
			return "order", oid
		}
	}
	return "", ""
}

func rowString(e *ActivityEntry, k string) (string, bool) {
	for _, m := range []map[string]any{e.After, e.Before} {
		if v, ok := m[k].(string); ok {
			return v, true
		}
	}
	return "", false
}

// idFieldKinds: change fields holding an id, resolved to a name for readers.
var idFieldKinds = map[string]string{"rider_id": "rider", "merchant_id": "merchant", "customer_id": "user", "user_id": "user", "order_id": "order"}

// rowFallbackLabel names a record from its own row (inserts and deletes carry the whole row).
func rowFallbackLabel(e *ActivityEntry) *string {
	if e.EntityType == nil {
		return nil
	}
	switch *e.EntityType {
	case "order":
		for _, m := range []map[string]any{e.After, e.Before} {
			if n, ok := m["order_number"].(float64); ok {
				l := fmt.Sprintf("#TZ-%d", int(n))
				return &l
			}
		}
	case "user", "merchant", "product", "category", "categories":
		if n, ok := rowString(e, "name"); ok {
			return &n
		}
	}
	return nil
}

// decorate fills the display fields of entries (already scanned) in one pass of lookups. mask hides phones and
// addresses inside the changes, like finish does for before/after. Call before finish, which masks before/after.
func (s *Service) decorate(ctx context.Context, entries []*ActivityEntry, mask bool) error {
	w := newLabelWants()
	for _, e := range entries {
		if k, id := lookupKind(e); k != "" {
			w.add(k, id)
		}
		if e.Kind == "change" {
			for _, m := range []map[string]any{e.Before, e.After} {
				for f, v := range m {
					if k, ok := idFieldKinds[f]; ok {
						if id, ok := v.(string); ok {
							w.add(k, id)
						}
					}
				}
			}
		}
	}
	if err := s.resolveLabels(ctx, w); err != nil {
		return err
	}
	for _, e := range entries {
		e.ActorRoleLabel = ActorRoleLabel(e.ActorRole)
		if k, id := lookupKind(e); k != "" {
			e.EntityLabel = w.label(k, id)
		}
		if e.EntityLabel == nil {
			e.EntityLabel = rowFallbackLabel(e)
		}
		if e.Kind != "change" {
			continue
		}
		e.DirectChange = e.App != nil && *e.App == "db"
		e.Changes = changesOf(e, w, mask)
		if e.Summary == "" {
			e.Summary = changeSummary(e)
		}
	}
	return nil
}

func changeSummary(e *ActivityEntry) string {
	et := ""
	if e.EntityType != nil {
		et = *e.EntityType
	}
	noun, ok := entityNouns[et]
	if !ok {
		noun = "Record"
	}
	phrase := noun
	if e.EntityLabel != nil {
		phrase += " " + *e.EntityLabel
	}
	if e.DirectChange {
		return "Direct database change · " + phrase
	}
	verb := "updated"
	switch {
	case strings.HasSuffix(e.Action, ".insert"):
		verb = "created"
	case strings.HasSuffix(e.Action, ".delete"):
		verb = "deleted"
	}
	return phrase + " " + verb
}

// changesOf lists the columns of an update whose value changed (insert and delete rows list none: the summary says it all).
func changesOf(e *ActivityEntry, w *labelWants, mask bool) []FieldChange {
	out := []FieldChange{}
	if !strings.HasSuffix(e.Action, ".update") {
		return out
	}
	et := ""
	if e.EntityType != nil {
		et = *e.EntityType
	}
	for f, after := range e.After {
		before := e.Before[f]
		if noiseField(f) || reflect.DeepEqual(before, after) {
			continue
		}
		if k, ok := idFieldKinds[f]; ok {
			before, after = idName(w, k, before), idName(w, k, after)
		}
		if mask {
			b, a := map[string]any{f: before}, map[string]any{f: after}
			maskValues(et, b)
			maskValues(et, a)
			before, after = b[f], a[f]
		}
		out = append(out, FieldChange{Field: f, Label: fieldLabel(f), Before: before, After: after})
	}
	sortChanges(out)
	return out
}

func idName(w *labelWants, kind string, v any) any {
	if id, ok := v.(string); ok {
		if l := w.label(kind, id); l != nil {
			return *l
		}
	}
	return v
}

func sortChanges(c []FieldChange) {
	for i := 1; i < len(c); i++ {
		for j := i; j > 0 && c[j].Field < c[j-1].Field; j-- {
			c[j], c[j-1] = c[j-1], c[j]
		}
	}
}
