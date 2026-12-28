package opcua

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

// startSubscription creates a real OPC UA subscription and monitored items for
// all configured tags, then launches a goroutine that forwards value-change
// notifications into d.subChannel as core.DataPoint values. It is called
// automatically after a successful connect when the driver is in
// subscription mode.
func (d *OPCUADriver) startSubscription(ctx context.Context) error {
	d.RLock()
	client := d.client
	tags := d.tags
	d.RUnlock()

	if client == nil || len(tags) == 0 {
		return fmt.Errorf("no client or tags to subscribe")
	}

	// Clean up any previous subscription (e.g. after reconnect).
	d.stopSubscription()

	notifyCh := make(chan *opcua.PublishNotificationData, 256)

	params := &opcua.SubscriptionParameters{
		Interval: d.subInterval,
	}
	sub, err := client.Subscribe(ctx, params, notifyCh)
	if err != nil {
		return fmt.Errorf("create subscription: %w", err)
	}

	// Build monitored-item requests with stable client handles and a
	// handle→tag-name map so we can resolve notifications back to tags.
	handleToTag := make(map[uint32]string, len(tags))
	items := make([]*ua.MonitoredItemCreateRequest, 0, len(tags))
	var handle uint32
	for tagName, tag := range tags {
		req := opcua.NewMonitoredItemCreateRequestWithDefaults(tag.node.NodeID, ua.AttributeIDValue, handle)
		items = append(items, req)
		handleToTag[handle] = tagName
		handle++
	}

	resp, err := sub.Monitor(ctx, ua.TimestampsToReturnBoth, items...)
	if err != nil {
		_ = sub.Cancel(ctx)
		return fmt.Errorf("monitor items: %w", err)
	}
	if resp == nil || len(resp.Results) != len(items) {
		_ = sub.Cancel(ctx)
		return fmt.Errorf("monitor items: invalid acknowledgement count")
	}
	for _, r := range resp.Results {
		if r == nil {
			_ = sub.Cancel(ctx)
			return fmt.Errorf("monitor items: missing acknowledgement")
		}
		if r.StatusCode != ua.StatusOK {
			_ = sub.Cancel(ctx)
			return fmt.Errorf("monitor item status: %v", r.StatusCode)
		}
	}

	d.Lock()
	d.subscription = sub
	d.handleToTag = handleToTag
	d.subNotifyCh = notifyCh
	d.Unlock()

	// Notification forwarding goroutine.
	d.subWg.Add(1)
	go d.subscriptionLoop(ctx, notifyCh, handleToTag, tags)

	slog.Info("opcua subscription active",
		"name", d.Name(), "subscription_id", sub.SubscriptionID, "items", len(items))
	return nil
}

// subscriptionLoop reads OPC UA publish notifications and forwards value
// changes to the driver's subChannel as core.DataPoint values. It exits when
// the driver context is cancelled or the notification channel is closed.
func (d *OPCUADriver) subscriptionLoop(ctx context.Context,
	notifyCh <-chan *opcua.PublishNotificationData,
	handleToTag map[uint32]string,
	tags map[string]*opcuaTag) {
	defer d.subWg.Done()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-notifyCh:
			if !ok {
				return
			}
			if msg == nil {
				continue
			}
			if msg.Error != nil {
				d.RecordError()
				slog.Warn("opcua subscription error", "name", d.Name(), "error", msg.Error)
				continue
			}
			notif, ok := msg.Value.(*ua.DataChangeNotification)
			if !ok || notif == nil {
				continue
			}
			// Timestamps are the local receive time.
			now := time.Now()
			for _, item := range notif.MonitoredItems {
				if item == nil || item.Value == nil {
					continue
				}
				tagName, found := handleToTag[item.ClientHandle]
				if !found {
					continue
				}

				var dp core.DataPoint
				if item.Value.Status != ua.StatusOK {
					// Non-OK statuses (including Uncertain) map to
					// QualityBad; the value is dropped (DataPoint
					// carries no per-value error).
					slog.Debug("opcua subscription bad status",
						"name", d.Name(), "tag", tagName, "status", item.Value.Status)
					dp = core.DataPoint{
						Driver:    d.Name(),
						Tag:       tagName,
						Quality:   core.QualityBad,
						Timestamp: now,
					}
				} else {
					tag := tags[tagName]
					if tag == nil || item.Value.Value == nil {
						continue
					}
					val := util.ApplyTransform(item.Value.Value.Value(), tag.scale, tag.offset)

					dp = core.DataPoint{
						Driver:    d.Name(),
						Tag:       tagName,
						Value:     val,
						Type:      tag.dt,
						Quality:   core.QualityGood,
						Timestamp: now,
					}
				}
				select {
				case d.subChannel <- dp:
				default:
					// subChannel full; drop to avoid blocking the notification loop.
					d.RecordError()
					slog.Warn("opcua subscription channel full, dropping data point",
						"name", d.Name(),
						"tag", dp.Tag,
						"driver", dp.Driver,
					)
				}
			}
		}
	}
}

// stopSubscription tears down an active subscription; it does not wait for
// the notification goroutine — Stop() waits via subWg. Safe to call when no
// subscription is active.
func (d *OPCUADriver) stopSubscription() {
	d.Lock()
	sub := d.subscription
	d.subscription = nil
	d.subNotifyCh = nil
	d.handleToTag = nil
	d.Unlock()

	if sub != nil {
		cancelCtx, cancelFn := context.WithTimeout(context.Background(), d.timeout)
		defer cancelFn()
		_ = sub.Cancel(cancelCtx)
	}
	// The library never closes notifyCh (send-only Notifs); the loop exits
	// when Stop() cancels the driver context and waits via subWg.
}
