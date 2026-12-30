// Package opcua implements the OPC UA client driver for CoreC.
package opcua

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/common/util"
	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/driverbase"
	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"
)

// TypeName is the protocol type identifier for the OPC UA driver.
const TypeName = "opcua"

// OPCUADriver implements core.Driver for OPC UA protocol.
type OPCUADriver struct {
	driverbase.BaseDriver

	endpoint       string
	securityPolicy string
	securityMode   string
	username       string
	password       string
	certFile       string
	keyFile        string
	timeout        time.Duration
	subBufferSize  int
	maxBatchSize   int

	client *opcua.Client

	*opcuaReadIndex

	subMode      bool
	subInterval  time.Duration
	subChannel   chan core.DataPoint
	subscription *opcua.Subscription
	handleToTag  map[uint32]string
	subNotifyCh  chan *opcua.PublishNotificationData
	subWg        sync.WaitGroup // tracks the subscription notification goroutine
}

// NewOPCUADriver creates a new OPC UA driver instance.
func NewOPCUADriver(config core.DriverConfig) (core.Driver, error) {
	bufSize := util.GetIntSetting(config.Settings, "subscription-buffer", 1024)
	if bufSize <= 0 {
		bufSize = 1024
	}
	d := &OPCUADriver{
		opcuaReadIndex: &opcuaReadIndex{tags: make(map[string]*opcuaTag)},
		subChannel:     make(chan core.DataPoint, bufSize),
		subBufferSize:  bufSize,
	}
	d.SetMeta(config.Name, TypeName, config)
	d.SetConnectFunc(func() error { return d.connect(d.Context()) })
	d.SetInitFunc(d.Init)
	d.SetCloseConnFunc(func() {
		if d.client != nil {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), d.timeout)
			defer closeCancel()
			_ = d.client.Close(closeCtx)
			d.client = nil
		}
	})
	d.SetExtraShutdown(func() {
		d.stopSubscription()
		d.subWg.Wait()
	})
	d.SetOnConnLost(func() {
		d.stopSubscription()
	})
	d.SetTagCountFunc(func() int { return len(d.tags) })
	return d, nil
}

func (d *OPCUADriver) Init(ctx context.Context, config core.DriverConfig) error {
	d.Lock()
	defer d.Unlock()

	d.SetMeta(config.Name, TypeName, config)
	settings := config.Settings

	// Parse endpoint
	if ep, ok := settings["endpoint"].(string); ok && ep != "" {
		d.endpoint = ep
	} else {
		return fmt.Errorf("opcua: endpoint is required (e.g. opc.tcp://192.168.1.10:4840)")
	}

	// Omitted settings must not carry credentials across endpoints on Restart.
	d.securityPolicy, _ = settings["security-policy"].(string)
	d.securityMode, _ = settings["security-mode"].(string)
	d.username, _ = settings["username"].(string)
	d.password, _ = settings["password"].(string)
	d.certFile, _ = settings["cert-file"].(string)
	d.keyFile, _ = settings["key-file"].(string)

	// Mode
	mode, _ := settings["mode"].(string)
	d.subMode = mode == "subscription"
	d.subInterval = util.GetDurationSetting(settings, "subscription-interval", 500*time.Millisecond)

	// Timeout
	d.timeout = util.GetDurationSetting(settings, "timeout", core.DefaultDriverTimeout)

	// Reconnect and batch settings
	d.ParseReconnectSettings(settings)
	d.maxBatchSize = util.GetIntSetting(settings, "max-batch-size", 1000)

	index := &opcuaReadIndex{tags: make(map[string]*opcuaTag, len(config.Tags))}
	entries := make([]opcuaTag, len(config.Tags))
	for i := range config.Tags {
		tag := &config.Tags[i]
		nodeID, err := ua.ParseNodeID(tag.Address)
		if err != nil {
			return fmt.Errorf("opcua tag %s: invalid NodeID %q: %w", tag.Name, tag.Address, err)
		}
		dt, ok := core.ParseDataType(tag.Type)
		if !ok {
			return fmt.Errorf("opcua tag %s: invalid data type %q", tag.Name, tag.Type)
		}
		entries[i] = opcuaTag{
			name: tag.Name, dt: dt, scale: tag.Scale, offset: tag.Offset,
			node: ua.ReadValueID{NodeID: nodeID, AttributeID: ua.AttributeIDValue, DataEncoding: &ua.QualifiedName{}},
		}
		index.tags[tag.Name] = &entries[i]
	}
	d.opcuaReadIndex = index

	slog.Info("opcua driver initialized",
		"name", d.Name(),
		"endpoint", d.endpoint,
		"tags", len(d.tags),
		"subscription_mode", d.subMode,
	)

	return nil
}

func (d *OPCUADriver) connect(ctx context.Context) error {
	opts := []opcua.Option{
		opcua.RequestTimeout(d.timeout),
	}

	if d.securityPolicy != "" {
		opts = append(opts, opcua.SecurityPolicy(d.securityPolicy))
	} else {
		slog.Warn("OPC UA connecting without security policy (SecurityPolicy#None — no encryption)",
			"driver", d.Name(), "endpoint", d.endpoint)
	}
	if d.securityMode != "" {
		opts = append(opts, opcua.SecurityModeString(d.securityMode))
	}
	if d.username != "" {
		opts = append(opts, opcua.AuthUsername(d.username, d.password))
	} else {
		slog.Warn("OPC UA connecting with anonymous authentication",
			"driver", d.Name(), "endpoint", d.endpoint)
		opts = append(opts, opcua.AuthAnonymous())
	}
	if d.certFile != "" && d.keyFile != "" {
		opts = append(opts, opcua.CertificateFile(d.certFile), opcua.PrivateKeyFile(d.keyFile))
	}

	client, err := opcua.NewClient(d.endpoint, opts...)
	if err != nil {
		return fmt.Errorf("failed to create opcua client: %w", err)
	}

	connCtx, connCancel := context.WithTimeout(ctx, d.timeout)
	defer connCancel()

	if err := client.Connect(connCtx); err != nil {
		return fmt.Errorf("failed to connect to opcua endpoint: %w", err)
	}

	d.Lock()
	d.client = client
	d.SetStateLocked(core.StateConnected)
	d.SetLastErrorLocked("")
	d.Unlock()

	slog.Info("opcua connected successfully", "name", d.Name(), "endpoint", d.endpoint)

	if d.subMode {
		if err := d.startSubscription(ctx); err != nil {
			slog.Warn("opcua subscription setup failed, falling back to polling reads",
				"name", d.Name(), "error", err)
		}
	}

	return nil
}

func (d *OPCUADriver) Subscribe(ctx context.Context, tags []string) (<-chan core.DataPoint, error) {
	if !d.subMode {
		return nil, core.ErrSubscribeNotSupported
	}
	return d.subChannel, nil
}

func (d *OPCUADriver) Capabilities() core.DriverCapabilities {
	return core.DriverCapabilities{
		CanRead:      true,
		CanWrite:     true,
		CanSubscribe: true,
		BatchRead:    true,
		MaxBatchSize: d.maxBatchSize,
	}
}

// handleConnLostIfCurrent tears the connection down for reconnection only
// when the connection that reported the error is still the driver's
// current connection. Parallel Read/Write tasks hold the client pointer
// they captured at entry; when a reconnect completes while such a task is
// still failing, the task's error belongs to a client that has already
// been replaced and must not tear down the fresh one.
func (d *OPCUADriver) handleConnLostIfCurrent(captured *opcua.Client) {
	d.RLock()
	current := d.client
	d.RUnlock()
	if current != captured {
		slog.Debug("ignoring connection error from a stale client", "name", d.Name())
		return
	}
	d.HandleConnectionLost()
}
