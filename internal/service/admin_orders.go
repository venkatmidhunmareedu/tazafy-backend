// Admin orders: admin order fixes (T6). Every mutating method runs in s.tx, validates a reason (requireReason) and writes s.event.
package service
