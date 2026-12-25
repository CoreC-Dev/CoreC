package main

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/engine"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

// Exercise the engine's node defaults and MQTT startup checks without starting
// the demo's drivers, HTTP listeners or persistent storage.
func checkDemoMQTT(t *testing.T, path string, cfg *core.Config) {
	t.Helper()
	mqtt := &core.Config{Node: cfg.Node}
	for _, tc := range cfg.Transports {
		if tc.Type == "mqtt" {
			mqtt.Transports = append(mqtt.Transports, tc)
		}
	}
	if len(mqtt.Transports) == 0 {
		return
	}
	broker, subscribed := startDemoBroker(t)
	for _, tc := range mqtt.Transports {
		if tc.Settings["broker"] != "tcp://broker:1883" {
			t.Fatalf("%s: expected the Compose broker", tc.Name)
		}
		tc.Settings["broker"] = broker
		tc.Settings["auto-reconnect"] = false
		tc.Settings["connect-retry"] = false
	}
	e := engine.New()
	if err := e.Start(t.Context(), mqtt); err != nil {
		t.Fatal(err)
	}
	defer e.Stop()

	waitSubscriptions(t, mqtt, subscribed)
	point := core.DataPoint{Driver: "plc", Tag: "temperature", Value: 42, Type: core.TypeFloat32}
	for _, tc := range mqtt.Transports {
		tr, ok := e.GetTransport(tc.Name)
		if !ok {
			t.Fatalf("%s: transport not started", tc.Name)
		}
		if err := tr.Publish(t.Context(), point); err != nil {
			t.Fatal(err)
		}
		checkDemoTopics(t, path, cfg, tc, tr)
	}
}

// Paho runs OnConnect asynchronously. Observe subscriptions before sending
// a point and waiting for its PUBACK on each client.
func waitSubscriptions(t *testing.T, mqtt *core.Config, subscribed <-chan string) {
	t.Helper()
	var want []string
	if mqtt.Node.ID != "" {
		want = append(want, "corec/_discovery/+")
	}
	for _, tc := range mqtt.Transports {
		for _, key := range []string{"command-topic", "data-topic"} {
			if topic, _ := tc.Settings[key].(string); topic != "" {
				want = append(want, topic)
			}
		}
		for _, key := range []string{"command-secret", "command-forward-secret"} {
			if secret, _ := tc.Settings[key].(string); strings.Contains(secret, "${") {
				t.Errorf("%s: unresolved %s", tc.Name, key)
			}
		}
	}
	var got []string
	for len(got) < len(want) {
		select {
		case topic := <-subscribed:
			got = append(got, topic)
		case <-time.After(3 * time.Second):
			t.Fatalf("subscriptions: got %v, want %v", got, want)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("subscriptions: got %v, want %v", got, want)
	}
}

func checkDemoTopics(t *testing.T, path string, cfg *core.Config, tc core.TransportConfig, tr core.Transport) {
	t.Helper()
	s := tc.Settings
	switch path {
	case "demo/chained/scenario7/corec-a.yaml":
		if s["command-topic"] != "edgeA/commands/#" || s["command-secret"] != "demo-command-secret" {
			t.Error("edge must subscribe to and authenticate the relay's commands")
		}
	case "demo/chained/scenario7/corec-b.yaml":
		if s["command-topic"] != "cloud/commands/#" || s["command-secret"] != "demo-cloud-secret" || s["data-topic"] != "edgeA/plc/#" {
			t.Error("relay must separate PLC data from authenticated cloud commands")
		}
		if s["command-forward-topic"] != "edgeA/commands/plc/temperature" || s["command-forward-secret"] != "demo-command-secret" {
			t.Error("relay must sign and publish to the edge command topic")
		}
		cmd := core.WriteCommand{Driver: "plc", Tag: "temperature", Value: 42, Type: core.TypeFloat32}
		if err := tr.(core.CommandForwarder).ForwardCommand(t.Context(), cmd); err != nil {
			t.Fatal(err)
		}
	case "demo/chained/scenario8/corec-a.yaml":
		if s["command-topic"] != "topo/edge-A/cmd/#" || s["command-secret"] != "demo-command-secret" {
			t.Error("expected authenticated, auto-generated edge command topic")
		}
		if len(cfg.Drivers) == 0 || !slices.ContainsFunc(cfg.Drivers[0].Tags, func(tag core.TagConfig) bool {
			return tag.Address == "40003" && tag.Name == "counter"
		}) {
			t.Error("expected mock PLC counter at 40003")
		}
	case "demo/chained/scenario8/corec-b.yaml":
		if s["command-topic"] != "" {
			t.Errorf("%s: data-only relay must disable command-topic", tc.Name)
		}
	}
}

// Acknowledge local MQTT clients without routing messages or echoing discovery.
func startDemoBroker(t *testing.T) (broker string, subscriptions <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	subscribed := make(chan string, 8)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				stop := context.AfterFunc(t.Context(), func() { conn.Close() })
				defer stop()
				serveDemoMQTT(t, conn, subscribed)
			})
		}
	})
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	return "tcp://" + ln.Addr().String(), subscribed
}

func serveDemoMQTT(t *testing.T, conn net.Conn, subscribed chan<- string) {
	for {
		packet, err := packets.ReadPacket(conn)
		if err != nil {
			return
		}
		var reply packets.ControlPacket
		switch p := packet.(type) {
		case *packets.ConnectPacket:
			reply = packets.NewControlPacket(packets.Connack)
		case *packets.SubscribePacket:
			ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
			ack.MessageID, ack.ReturnCodes = p.MessageID, p.Qoss
			reply = ack
		case *packets.UnsubscribePacket:
			ack := packets.NewControlPacket(packets.Unsuback).(*packets.UnsubackPacket)
			ack.MessageID = p.MessageID
			reply = ack
		case *packets.PublishPacket:
			if strings.ContainsAny(p.TopicName, "+#") {
				t.Errorf("wildcard in MQTT publish topic %q", p.TopicName)
			}
			if p.Qos == 0 { // discovery heartbeat
				continue
			}
			ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
			ack.MessageID = p.MessageID
			reply = ack
		default:
			return
		}
		if err := reply.Write(conn); err != nil {
			return
		}
		if p, ok := packet.(*packets.SubscribePacket); ok {
			for _, topic := range p.Topics {
				select {
				case subscribed <- topic:
				case <-t.Context().Done():
					return
				}
			}
		}
	}
}
