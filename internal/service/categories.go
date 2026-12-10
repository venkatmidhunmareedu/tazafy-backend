// Product categories: the public list and the admin's management of it. products.category holds categories.key,
// which never changes after creation, so renaming a category touches no product.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Category struct {
	ID           string  `json:"id"`
	Key          string  `json:"key"`
	Name         string  `json:"name"`
	Icon         string  `json:"icon"`
	ImageURL     *string `json:"image_url"`
	IsActive     bool    `json:"is_active"`
	ProductCount int     `json:"product_count,omitempty"`
}

var (
	errCategoryExists  = fail(http.StatusConflict, "category_exists", "A category with this name already exists.")
	errCategoryMissing = fail(http.StatusNotFound, "not_found", "Category not found.")
	errCategoryInUse   = fail(http.StatusConflict, "category_in_use", "Products still use this category. Choose where to move them.")
	errCategoryTarget  = fail(http.StatusUnprocessableEntity, "invalid_move_to", "Choose a different, existing category.")
	errCategoryName    = fail(http.StatusUnprocessableEntity, "invalid_name", "Enter a name of up to 40 characters.")
	errCategoryIcon    = fail(http.StatusUnprocessableEntity, "invalid_icon", "Unknown icon name.")
	errCategoryImage   = fail(http.StatusUnprocessableEntity, "invalid_image_url", "The photo link must start with http:// or https://.")
	errCategoryOrder   = fail(http.StatusUnprocessableEntity, "invalid_order", "Send every category id exactly once.")
)

var iconRe = regexp.MustCompile(`^[a-z0-9-]{1,60}$`)

const categoryCols = `id, key, name, icon, image_url, is_active`

func scanCategories(rows pgx.Rows, counted bool) ([]Category, error) {
	defer rows.Close()
	out := []Category{}
	for rows.Next() {
		var c Category
		dst := []any{&c.ID, &c.Key, &c.Name, &c.Icon, &c.ImageURL, &c.IsActive}
		if counted {
			dst = append(dst, &c.ProductCount)
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Categories returns the visible categories in display order.
func (s *Service) Categories(ctx context.Context) ([]Category, error) {
	rows, err := s.Pool.Query(ctx, `select `+categoryCols+` from categories where is_active order by sort_order, name`)
	if err != nil {
		return nil, err
	}
	return scanCategories(rows, false)
}

// AdminCategories returns every category, hidden ones included, with how many products (all shops) use each.
func (s *Service) AdminCategories(ctx context.Context) ([]Category, error) {
	rows, err := s.Pool.Query(ctx, `select `+categoryCols+`, (select count(*) from products p where p.category = c.key)
		from categories c order by sort_order, name`)
	if err != nil {
		return nil, err
	}
	return scanCategories(rows, true)
}

type CategoryIn struct {
	Name     *string `json:"name"`
	Icon     *string `json:"icon"`
	ImageURL *string `json:"image_url"` // "" removes the photo
	IsActive *bool   `json:"is_active"`
}

func (in *CategoryIn) clean() error {
	if in.Name != nil {
		name, n := trimLen(*in.Name)
		if n == 0 || n > 40 {
			return errCategoryName
		}
		in.Name = &name
	}
	if in.Icon != nil && !iconRe.MatchString(*in.Icon) {
		return errCategoryIcon
	}
	if in.ImageURL != nil {
		u := strings.TrimSpace(*in.ImageURL)
		if u != "" && (len(u) > 500 || !(strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://"))) {
			return errCategoryImage
		}
		in.ImageURL = &u
	}
	return nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func duplicate(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

// AdminCreateCategory adds a category at the end of the list.
func (s *Service) AdminCreateCategory(ctx context.Context, in CategoryIn) (*Category, error) {
	if err := in.clean(); err != nil {
		return nil, err
	}
	if in.Name == nil {
		return nil, errCategoryName
	}
	key := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(*in.Name), "-"), "-")
	if key == "" {
		key = "category" // a name with no latin letters or digits
	}
	var c Category
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// A renamed category keeps its old key, so the slug of a new name may be taken.
		base := key
		for i := 2; ; i++ {
			var taken bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from categories where key = $1)`, key).Scan(&taken); err != nil {
				return err
			}
			if !taken {
				break
			}
			key = fmt.Sprintf("%s-%d", base, i)
		}
		err := tx.QueryRow(ctx, `insert into categories (key, name, icon, image_url, is_active, sort_order)
			values ($1, $2, coalesce($3, 'basket-outline'), nullif($4, ''), coalesce($5, true),
				(select coalesce(max(sort_order), 0) + 10 from categories))
			returning `+categoryCols, key, *in.Name, in.Icon, in.ImageURL, in.IsActive).
			Scan(&c.ID, &c.Key, &c.Name, &c.Icon, &c.ImageURL, &c.IsActive)
		if duplicate(err) {
			return errCategoryExists
		}
		if err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "category.created", EntityType: "category", EntityID: c.ID,
			Summary: fmt.Sprintf("{actor} added the category %s", c.Name)})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.categoriesChanged(ctx)
	return &c, nil
}

// AdminUpdateCategory changes the given fields only.
func (s *Service) AdminUpdateCategory(ctx context.Context, id string, in CategoryIn) (*Category, error) {
	if err := in.clean(); err != nil {
		return nil, err
	}
	var c Category
	err := s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `update categories set name = coalesce($2, name), icon = coalesce($3, icon),
			image_url = case when $4::text is null then image_url else nullif($4, '') end, is_active = coalesce($5, is_active)
			where id = $1 returning `+categoryCols, id, in.Name, in.Icon, in.ImageURL, in.IsActive).
			Scan(&c.ID, &c.Key, &c.Name, &c.Icon, &c.ImageURL, &c.IsActive)
		if errors.Is(err, pgx.ErrNoRows) {
			return errCategoryMissing
		}
		if duplicate(err) {
			return errCategoryExists
		}
		if err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "category.updated", EntityType: "category", EntityID: c.ID,
			Summary: fmt.Sprintf("{actor} changed the category %s", c.Name)})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.categoriesChanged(ctx)
	return &c, nil
}

// AdminReorderCategories sets the display order; ids must list every category once.
func (s *Service) AdminReorderCategories(ctx context.Context, ids []string) error {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var total, matched int
		// Compared as text so a malformed id is a mismatch, not a database error.
		if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where id::text = any($1)) from categories`, ids).
			Scan(&total, &matched); err != nil {
			return err
		}
		if len(ids) != total || matched != total {
			return errCategoryOrder
		}
		if _, err := tx.Exec(ctx, `update categories c set sort_order = o.n * 10
			from unnest($1::text[]) with ordinality as o(id, n) where c.id::text = o.id`, ids); err != nil {
			return err
		}
		_, err := s.event(ctx, tx, Event{Action: "category.reordered", EntityType: "category",
			Summary: "{actor} reordered the categories"})
		return err
	})
	if err == nil {
		s.categoriesChanged(ctx)
	}
	return err
}

// AdminDeleteCategory removes a category. If products use it, moveTo (another category's id) says where they go.
func (s *Service) AdminDeleteCategory(ctx context.Context, id, moveTo string) error {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var key, name string
		err := tx.QueryRow(ctx, `select key, name from categories where id = $1 for update`, id).Scan(&key, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return errCategoryMissing
		}
		if err != nil {
			return err
		}
		var used int
		if err := tx.QueryRow(ctx, `select count(*) from products where category = $1`, key).Scan(&used); err != nil {
			return err
		}
		meta := map[string]any{}
		if used > 0 {
			if moveTo == "" {
				return errCategoryInUse
			}
			var toKey, toName string
			err := tx.QueryRow(ctx, `select key, name from categories where id::text = $1 and id <> $2`, moveTo, id).Scan(&toKey, &toName)
			if errors.Is(err, pgx.ErrNoRows) {
				return errCategoryTarget
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update products set category = $2 where category = $1`, key, toKey); err != nil {
				return err
			}
			meta = map[string]any{"moved_products": used, "moved_to": toName}
		}
		if _, err := tx.Exec(ctx, `delete from categories where id = $1`, id); err != nil {
			return err
		}
		_, err = s.event(ctx, tx, Event{Action: "category.deleted", EntityType: "category", EntityID: id,
			Summary: fmt.Sprintf("{actor} deleted the category %s", name), Meta: meta})
		return err
	})
	if err == nil {
		s.categoriesChanged(ctx)
	}
	return err
}

// categoriesChanged tells every shop's screens to refetch their catalog.
func (s *Service) categoriesChanged(ctx context.Context) {
	rows, err := s.Pool.Query(ctx, `select id::text from merchants`)
	if err != nil {
		return // a lost event only delays other screens until their next refetch
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, id := range ids {
		s.catalogChangedNow(ctx, id)
	}
}
