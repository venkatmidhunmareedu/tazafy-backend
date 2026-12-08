# Tazafy API contract (v1)

Source of truth shared by the backend and the three apps. Status per section:
**[step 2]** being built now · **[step 4]** merchant, not built yet · **[step 5]** rider, not built yet.
Apps must code against this file, not against guesses.

## Conventions
- Base URL from app config (`EXPO_PUBLIC_API_URL`), all paths under `/v1`. JSON only.
- Auth: `Authorization: Bearer <access_token>`. On 401, call refresh once, retry once, else sign out.
- Errors: `{"error":{"code":"snake_case","message":"human text"}}`. Apps switch on `code`.
- Money: rupees as a JSON number with 2 decimals (`149.00`). IDs are UUID strings. Times are RFC 3339 UTC.
- Common codes: `unauthorized` 401, `account_blocked` 403, `forbidden` 403, `not_found` 404,
  `validation_failed` 422, `rate_limited` 429.

## Auth [step 2]
| Method | Path | Body | 200 response |
|---|---|---|---|
| POST | /v1/auth/google | `{id_token, phone?, name?}` | `Session` · 422 `profile_required` · 409 `phone_taken` |
| POST | /v1/auth/login | `{phone, password}` (staff) | `Session` · 401 `invalid_credentials` · 429 |
| POST | /v1/auth/refresh | `{refresh_token}` | `Session` (old refresh token is now dead) |
| POST | /v1/auth/logout | `{refresh_token}` | 204 |
| GET | /v1/me | — | `Me` |

```ts
type Session = { access_token: string; refresh_token: string; expires_in: number /* seconds */; user: Me };
type Me = { id: string; phone: string; name: string; is_rider: boolean;
            merchants: { merchant_id: string; role: 'owner' | 'staff' }[] };
```

## Customer [step 2]
| Method | Path | Notes |
|---|---|---|
| GET | /v1/catalog?merchant_id= | public. `{merchant:{id,name,is_open}, products: Product[]}` |
| POST | /v1/orders | `{idempotency_key, merchant_id?, customer_name?, address, lat?, lng?, items:[{product_id, quantity}]}` → 201 `PlaceOrderResult` |
| GET | /v1/orders | `OrderSummary[]` (own) |
| GET | /v1/orders/{id} | `OrderDetail` (own) |
| POST | /v1/orders/{id}/cancel | only while `placed` |
| GET / POST | /v1/addresses | `Address[]` / `{label, lat, lng, detail}` |
| POST | /v1/app-errors | diagnostics, 204 |

Order errors: `shop_closed` 409, `customer_blocked` 403, `open_order_exists` 409, `product_not_found` 404,
`out_of_stock` 409, `cod_cap_exceeded` 422, `idempotency_conflict` 409, `not_cancellable` 409.

```ts
type OrderStatus = 'placed' | 'accepted' | 'packing' | 'ready' | 'cancelled';
type DeliveryStatus = 'assigned' | 'accepted' | 'declined' | 'picked_up' | 'arrived' | 'delivered' | 'failed';
type Product = { id: string; category: string; name: string; description: string | null; price: number;
                 unit: string; stock_qty: number; image_url: string | null; is_active: boolean };
type OrderItem = { product_id: string; name: string; unit: string; quantity: number; unit_price: number };
```

## Merchant [step 4]
Caller must be a member of `{mid}` (else 403 `forbidden`). `delivery_code` is NEVER returned to merchants.

| Method | Path | Body / query | Response |
|---|---|---|---|
| GET | /v1/merchant/shops | — | `Shop[]` (the caller's shops) |
| PATCH | /v1/merchant/{mid}/shop | `{is_open?, cod_cap_unknown?}` | `Shop` |
| GET | /v1/merchant/{mid}/orders | `?bucket=new\|preparing\|ready\|out\|done&limit=&before=` | `MerchantOrder[]` |
| GET | /v1/merchant/{mid}/orders/{id} | — | `MerchantOrder` |
| POST | /v1/merchant/{mid}/orders/{id}/accept | `{trust_customer?: boolean}` | `MerchantOrder` |
| POST | /v1/merchant/{mid}/orders/{id}/reject | `{reason: string}` | `MerchantOrder` (stock restored) |
| POST | /v1/merchant/{mid}/orders/{id}/status | `{status: 'packing' \| 'ready'}` | `MerchantOrder` |
| POST | /v1/merchant/{mid}/orders/{id}/assign | `{rider_id}` | `MerchantOrder` (order must be `ready`) |
| POST | /v1/merchant/{mid}/orders/{id}/override-delivery | `{reason: string}` | `MerchantOrder` (marks delivered without code; logged) |
| GET | /v1/merchant/{mid}/riders | — | `RiderRef[]` |
| GET | /v1/merchant/{mid}/products | `?include_inactive=true` | `Product[]` |
| POST | /v1/merchant/{mid}/products | `{category, name, description?, price, unit, stock_qty, image_url?}` | `Product` |
| PATCH | /v1/merchant/{mid}/products/{pid} | any of `{category,name,description,price,unit,image_url,is_active}` | `Product` |
| POST | /v1/merchant/{mid}/products/{pid}/stock | `{delta: number}` (integer, may be negative; result ≥ 0) | `Product` |
| GET | /v1/merchant/{mid}/customers | `?trust=unknown\|trusted\|blocked` | `MerchantCustomer[]` |
| POST | /v1/merchant/{mid}/customers/{user_id}/trust | `{trust_level: 'unknown' \| 'trusted' \| 'blocked'}` | `MerchantCustomer` |
| GET | /v1/merchant/{mid}/events | SSE stream | see Realtime |

Buckets: `new` = status `placed`; `preparing` = `accepted`/`packing`; `ready` = `ready` with no active delivery;
`out` = delivery `assigned`/`accepted`/`picked_up`/`arrived`; `done` = delivered, failed or cancelled.
Invalid transitions → 409 `invalid_transition`.

```ts
type Shop = { merchant_id: string; name: string; is_open: boolean; cod_cap_unknown: number; role: 'owner' | 'staff' };
type RiderRef = { rider_id: string; name: string; phone: string; is_online: boolean };
type MerchantCustomer = { user_id: string; name: string; phone: string;
                          trust_level: 'unknown' | 'trusted' | 'blocked'; strikes: number };
type MerchantOrder = {
  order_id: string; order_number: number; status: OrderStatus; created_at: string;
  total: number; item_count: number; items: OrderItem[];
  customer: MerchantCustomer;                    // phone/name are the order-time snapshot
  address: string; lat: number | null; lng: number | null;
  cancel_reason: string | null;
  delivery: null | { delivery_id: string; status: DeliveryStatus; rider: RiderRef | null;
                     failure_reason: string | null; cod_amount: number; cod_collected: boolean;
                     assigned_at: string; picked_up_at: string | null; delivered_at: string | null };
};
```

## Rider [step 5]
Caller must have a rider profile (else 403 `forbidden`). A rider sees only deliveries assigned to them.

| Method | Path | Body | Response |
|---|---|---|---|
| GET | /v1/rider/me | — | `RiderState` |
| POST | /v1/rider/status | `{is_online: boolean}` | `RiderState` |
| POST | /v1/rider/location | `{lat, lng}` | 204 |
| GET | /v1/rider/deliveries | `?scope=active\|today` | `RiderDelivery[]` |
| GET | /v1/rider/deliveries/{id} | — | `RiderDelivery` |
| POST | /v1/rider/deliveries/{id}/accept | — | `RiderDelivery` |
| POST | /v1/rider/deliveries/{id}/decline | — | 204 (order returns to the merchant's `ready` bucket) |
| POST | /v1/rider/deliveries/{id}/picked-up | — | `RiderDelivery` |
| POST | /v1/rider/deliveries/{id}/arrived | — | `RiderDelivery` |
| POST | /v1/rider/deliveries/{id}/delivered | `{delivery_code: string, cod_collected: boolean}` | `RiderDelivery` · 422 `wrong_code` · 429 `code_attempts_exceeded` |
| POST | /v1/rider/deliveries/{id}/failed | `{reason: 'refused' \| 'not_found' \| 'other', note?: string}` | `RiderDelivery` |
| GET | /v1/rider/events | SSE stream | see Realtime |

```ts
type RiderState = { rider_id: string; name: string; is_online: boolean };
type RiderDelivery = {
  delivery_id: string; status: DeliveryStatus; order_id: string; order_number: number;
  shop: { merchant_id: string; name: string };
  customer: { name: string; phone: string };
  address: string; lat: number | null; lng: number | null;
  items: OrderItem[]; item_count: number;
  cod_amount: number;                              // cash to collect; 0 if nothing due
  assigned_at: string; picked_up_at: string | null; delivered_at: string | null;
  failure_reason: string | null;
};
```
The rider never receives `delivery_code`; they type what the customer shows them.

## Clarifications (added 2026-12-08 after the apps were built)
- `PATCH .../products/{pid}`: JSON `null` for `description` or `image_url` clears it; an absent key leaves it unchanged.
- `POST .../delivered`: `cod_collected: false` is valid when `cod_amount` is 0. Only `cod_amount > 0` without `true` is 422.
- `POST .../failed`: `note` ≤ 200 chars.
- `GET .../orders`: default `limit` 50, max 100; `before` is an RFC 3339 `created_at` cursor.
- A delivered order keeps `status: 'ready'`; apps tell it apart by `delivery.status`.
- Both `owner` and `staff` may use every merchant route (no role gating in v1).
- A `declined` delivery counts as "no active delivery": the order is back in the `ready` bucket.
- `RiderDelivery` has no `cod_collected` field: a `delivered` delivery with `cod_amount > 0` always had cash confirmed.

## Realtime (SSE) [steps 4–5]
`GET .../events` with the Bearer header, `Accept: text/event-stream`. The server sends a comment line `: ping`
every 25 s. Each event is small; the app refetches the affected resource rather than trusting the payload.

```
event: order_placed        data: {"order_id":"…","order_number":12}
event: order_updated       data: {"order_id":"…"}
event: delivery_updated    data: {"order_id":"…","delivery_id":"…"}      (merchant stream)
event: delivery_assigned   data: {"delivery_id":"…"}                     (rider stream)
event: delivery_updated    data: {"delivery_id":"…"}                     (rider stream)
```
On reconnect the app refetches its lists (no event replay in v1).
