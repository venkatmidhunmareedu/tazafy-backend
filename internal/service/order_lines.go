// Lines the shop types onto an order for the customer's note. They have no product and never touch stock.
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
)

const maxAddedLines = 20

var errTooManyLines = fail(http.StatusUnprocessableEntity, "too_many_items", "Too many added items on this order.")

type AddedLineInput struct {
	Name      string      `json:"name"`
	Quantity  int         `json:"quantity"`
	UnitPrice json.Number `json:"unit_price"`
}

func (in *AddedLineInput) validate() error {
	name, n := trimLen(in.Name)
	if n == 0 || n > 100 {
		return invalid("name must be 1 to 100 characters.")
	}
	in.Name = name
	if in.Quantity < 1 || in.Quantity > 50 {
		return errInvalidQty
	}
	price := in.UnitPrice.String()
	if v, err := in.UnitPrice.Float64(); !moneyRe.MatchString(price) || err != nil || v <= 0 || v > 100000 {
		return invalid("unit_price must be an amount above 0, like 70 or 49.50.")
	}
	return nil
}

// changeLines runs fn on an order that is not yet packed (the cash amount is fixed from 'ready'), then re-totals and
// records it.
func (s *Service) changeLines(ctx context.Context, merchant, orderID, action, summary string, fn func(tx pgx.Tx) error) (*MerchantOrder, error) {
	return s.merchantAction(ctx, merchant, orderID, func(tx pgx.Tx, o *orderLock) error {
		if o.status != "placed" && o.status != "accepted" && o.status != "packing" {
			return errTransition
		}
		if err := fn(tx); err != nil {
			return err
		}
		var total string
		if err := tx.QueryRow(ctx, `update orders set total_amount = delivery_fee + (select sum(quantity * unit_price) from order_items where order_id = $1)
			where id = $1 returning total_amount::text`, o.id).Scan(&total); err != nil {
			return err
		}
		if _, err := s.event(ctx, tx, Event{Action: action, EntityType: "order", EntityID: o.id, MerchantID: o.merchant,
			Summary: fmt.Sprintf("{actor} %s %s", summary, orderRef(o.number)),
			Meta:    map[string]any{"order_id": o.id, "order_number": o.number, "total_amount": total}}); err != nil {
			return err
		}
		return s.orderEvent(ctx, tx, o)
	})
}

func (s *Service) AddOrderLine(ctx context.Context, merchant, orderID string, in AddedLineInput) (*MerchantOrder, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	return s.changeLines(ctx, merchant, orderID, "order.item_added", "added "+in.Name+" to", func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from order_items where order_id = $1 and product_id is null`, orderID).Scan(&n); err != nil {
			return err
		}
		if n >= maxAddedLines {
			return errTooManyLines
		}
		_, err := tx.Exec(ctx, `insert into order_items (order_id, name, quantity, unit_price) values ($1, $2, $3, $4::text::numeric)`,
			orderID, in.Name, in.Quantity, in.UnitPrice.String())
		return err
	})
}

// UpdateOrderLine changes an added line; catalog lines are not editable.
func (s *Service) UpdateOrderLine(ctx context.Context, merchant, orderID, lineID string, in AddedLineInput) (*MerchantOrder, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	return s.changeLines(ctx, merchant, orderID, "order.item_changed", "changed "+in.Name+" on", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update order_items set name = $3, quantity = $4, unit_price = $5::text::numeric
			where id = $1 and order_id = $2 and product_id is null`, lineID, orderID, in.Name, in.Quantity, in.UnitPrice.String())
		if err == nil && tag.RowsAffected() == 0 {
			return errMissing
		}
		return err
	})
}

func (s *Service) RemoveOrderLine(ctx context.Context, merchant, orderID, lineID string) (*MerchantOrder, error) {
	return s.changeLines(ctx, merchant, orderID, "order.item_removed", "removed an item from", func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from order_items where id = $1 and order_id = $2 and product_id is null`, lineID, orderID)
		if err == nil && tag.RowsAffected() == 0 {
			return errMissing
		}
		return err
	})
}
