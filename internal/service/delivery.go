package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// DeliveryQuote is what a delivery to one point costs. Fee is whole rupees.
type DeliveryQuote struct {
	Enabled    bool     `json:"enabled"`
	DistanceKm *float64 `json:"distance_km"`
	Fee        float64  `json:"fee"`
}

var (
	errLocationRequired = fail(http.StatusUnprocessableEntity, "location_required", "Pin your location on the map to place an order.")
	errOutOfArea        = fail(http.StatusUnprocessableEntity, "out_of_delivery_area", "This shop does not deliver that far.")
	errFeeChanged       = fail(http.StatusUnprocessableEntity, "delivery_fee_changed", "The delivery fee changed. Check your total.")
)

var osrmClient = &http.Client{Timeout: time.Second}

// DeliveryQuote prices a delivery from the shop (empty: earliest merchant) to a point. It calls OSRM, so never
// call it while a transaction holds locks.
func (s *Service) DeliveryQuote(ctx context.Context, merchantID string, lat, lng *float64) (*DeliveryQuote, error) {
	if !validPoint(lat, lng) {
		return nil, errInvalidPoint
	}
	var shopLat, shopLng, maxKm *float64
	var perKm, base, freeKm, factor float64
	err := s.Pool.QueryRow(ctx, `select lat, lng, delivery_per_km, delivery_base_fee, delivery_free_km, delivery_max_km, road_factor
		from merchants where $1::uuid is null or id = $1 order by created_at, id limit 1`, nullUUID(merchantID)).
		Scan(&shopLat, &shopLng, &perKm, &base, &freeKm, &maxKm, &factor)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMerchantNotFound
	}
	if err != nil {
		return nil, err
	}
	if shopLat == nil || shopLng == nil || (perKm == 0 && base == 0) {
		return &DeliveryQuote{}, nil
	}
	if lat == nil {
		return nil, errLocationRequired
	}
	km, err := s.osrmKm(ctx, *shopLat, *shopLng, *lat, *lng)
	if err != nil {
		log.Printf("delivery distance: using straight line x %v: %v", factor, err)
		km = haversineKm(*shopLat, *shopLng, *lat, *lng) * factor
	}
	km = math.Round(km*10) / 10
	if maxKm != nil && km > *maxKm {
		return nil, errOutOfArea
	}
	return &DeliveryQuote{Enabled: true, DistanceKm: &km, Fee: math.Round(base + perKm*math.Max(0, km-freeKm))}, nil
}

// osrmKm is the road distance. OSRM takes longitude first.
func (s *Service) osrmKm(ctx context.Context, fromLat, fromLng, toLat, toLng float64) (float64, error) {
	if s.OSRMURL == "" {
		return 0, errors.New("OSRM_URL is not set")
	}
	url := fmt.Sprintf("%s/route/v1/driving/%f,%f;%f,%f?overview=false", s.OSRMURL, fromLng, fromLat, toLng, toLat)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	res, err := osrmClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	var out struct {
		Code   string `json:"code"`
		Routes []struct {
			Distance float64 `json:"distance"` // metres
		} `json:"routes"`
		Waypoints []struct {
			Distance float64 `json:"distance"` // metres from the point to the road it was moved to
		} `json:"waypoints"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return 0, err
	}
	if out.Code != "Ok" || len(out.Routes) == 0 {
		return 0, fmt.Errorf("OSRM answered %q", out.Code)
	}
	// OSRM starts and ends on the nearest mapped road; without the gap a pin far from any road is undercharged.
	metres := out.Routes[0].Distance
	for _, w := range out.Waypoints {
		metres += w.Distance
	}
	return metres / 1000, nil
}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	a := math.Pow(math.Sin(rad(lat2-lat1)/2), 2) + math.Cos(rad(lat1))*math.Cos(rad(lat2))*math.Pow(math.Sin(rad(lng2-lng1)/2), 2)
	return 2 * 6371 * math.Asin(math.Sqrt(a))
}
