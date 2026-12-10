package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// Tracking is where an order's rider is. Active is false unless the order is on its way and a recent position exists.
type Tracking struct {
	Active     bool         `json:"active"`
	RiderName  string       `json:"rider_name,omitempty"`
	Rider      *Point       `json:"rider,omitempty"`
	Route      [][2]float64 `json:"route,omitempty"` // [lng, lat] pairs from the rider to the door
	ETAMinutes *int         `json:"eta_minutes,omitempty"`
}

type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// Tracking shows the rider to the order's own customer, only between pickup and delivery.
func (s *Service) Tracking(ctx context.Context, userID, orderID string) (*Tracking, error) {
	var toLat, toLng, lat, lng *float64
	var status, name *string
	var seen *time.Time
	err := s.Pool.QueryRow(ctx, `select o.delivery_lat, o.delivery_lng, d.status, u.name, r.last_lat, r.last_lng, r.last_seen_at
		from orders o left join deliveries d on d.order_id = o.id left join riders r on r.id = d.rider_id left join users u on u.id = r.user_id
		where o.id = $1 and o.customer_id = $2`, orderID, userID).Scan(&toLat, &toLng, &status, &name, &lat, &lng, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	onTheWay := status != nil && (*status == "picked_up" || *status == "arrived")
	// An old position would show the rider somewhere they have left.
	if !onTheWay || lat == nil || lng == nil || seen == nil || time.Since(*seen) > 5*time.Minute {
		return &Tracking{}, nil
	}
	t := &Tracking{Active: true, Rider: &Point{*lat, *lng}}
	if name != nil {
		t.RiderName = *name
	}
	if toLat != nil && toLng != nil {
		t.Route, t.ETAMinutes = s.osrmRoute(ctx, *lat, *lng, *toLat, *toLng)
	}
	return t, nil
}

// osrmRoute is the line and time to draw; both are nil when OSRM cannot say, and the map shows only the rider.
func (s *Service) osrmRoute(ctx context.Context, fromLat, fromLng, toLat, toLng float64) ([][2]float64, *int) {
	if s.OSRMURL == "" {
		return nil, nil
	}
	url := fmt.Sprintf("%s/route/v1/driving/%f,%f;%f,%f?overview=full&geometries=geojson", s.OSRMURL, fromLng, fromLat, toLng, toLat)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil
	}
	res, err := osrmClient.Do(req)
	if err != nil {
		return nil, nil
	}
	defer res.Body.Close()
	var out struct {
		Routes []struct {
			Duration float64 `json:"duration"` // seconds
			Geometry struct {
				Coordinates [][2]float64 `json:"coordinates"`
			} `json:"geometry"`
		} `json:"routes"`
	}
	if json.NewDecoder(res.Body).Decode(&out) != nil || len(out.Routes) == 0 {
		return nil, nil
	}
	min := int(math.Ceil(out.Routes[0].Duration / 60))
	return out.Routes[0].Geometry.Coordinates, &min
}
