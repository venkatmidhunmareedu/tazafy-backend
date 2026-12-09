// Admin alerts: push alerts and the admin event stream (T8). Every mutating method runs in s.tx, validates a reason (requireReason) and writes s.event.
package service
