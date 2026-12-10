package core

import "fmt"

// DeliveryMode says when a message reaches a worker that is working. The zero
// value is DeliveryQueue; the JSON field is "delivery" and stays out of a
// request that queues, so an older service still accepts it.
type DeliveryMode string

const (
	// DeliveryQueue waits for the running request to end (the default).
	DeliveryQueue DeliveryMode = "queue"
	// DeliveryInterrupt stops the running request and starts the message at
	// once, ahead of queued messages.
	DeliveryInterrupt DeliveryMode = "interrupt"
	// DeliveryNow sends the message into the running turn, which goes on
	// (send_now.go).
	DeliveryNow DeliveryMode = "now"
)

// deliveryModes are the values a caller may name, in the order the error
// message lists them.
var deliveryModes = []DeliveryMode{DeliveryQueue, DeliveryInterrupt, DeliveryNow}

// normalized returns the mode a request records: the default is the empty
// value, so a retry that names it still matches the original submission.
func (d DeliveryMode) normalized() DeliveryMode {
	if d == DeliveryQueue {
		return ""
	}
	return d
}

// deliveryPlan is what a delivery mode does to a worker at the moment the
// message is accepted. A new mode adds a field here and a case in
// planDeliveryLocked.
type deliveryPlan struct {
	// front puts the message ahead of the messages already queued.
	front bool
	// stop, when set, stops the running request with this source before the
	// message starts.
	stop *CancelSource
	// target is the request the stop is meant for. Acceptance stops it only
	// if it still runs then.
	target *requestRun
	// into, when set, is the running request whose turn takes the message
	// (delivery now); no request is recorded for it.
	into *requestRun
}

func (d DeliveryMode) validate() error {
	if d == "" {
		return nil
	}
	for _, mode := range deliveryModes {
		if d == mode {
			return nil
		}
	}
	return fmt.Errorf("unknown delivery %q: use queue, interrupt or now", string(d))
}
