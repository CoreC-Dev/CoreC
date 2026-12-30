package engine

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
	"github.com/CoreC-Dev/CoreC/log"
)

// loggerInjector is an optional interface that drivers implement to
// receive a structured Logger. The engine calls SetLogger during
// AddDriver if the driver supports it.
type loggerInjector interface {
	SetLogger(core.Logger)
}

// metricsInjector is an optional interface that drivers implement to
// receive a Metrics backend. The engine calls SetMetrics during
// AddDriver if the driver supports it.
type metricsInjector interface {
	SetMetrics(core.Metrics)
}

// driverRegistry groups the southbound driver concern: the live driver
// map, the last-applied driver configs (for tag-file watcher rebuilds),
// the per-driver tag-file watchers, and the tag-group enrichment map.
// CoreCEngine keeps thin forwarders to this role so the
// core.DriverManager method set is unchanged.
type driverRegistry struct {
	// Serialize replacement with removal, including the watcher handoff.
	// Watcher callbacks never take this lock: retirement joins the callback.
	changeMu sync.Mutex

	drivers        map[string]core.Driver
	writeRevisions map[string]string

	// driverConfigs stores the last-applied DriverConfig per driver name,
	// so tag-file watchers can rebuild the config with updated tags.
	driverConfigs map[string]core.DriverConfig

	// tagFileWatchers tracks per-driver hot-reload watchers for tags-file.
	// Keyed by driver name; nil entry means no watcher for that driver.
	tagFileWatchers map[string]*tagFileWatcher

	// Tag positions are immutable for one driver revision. Read enrichment
	// and write protection share the same names and configuration.
	tagIndexes map[string]installedTags

	// eng is the owning engine: AddDriver/RemoveDriver reach the shared
	// lock, lifecycle context, scheduler, and default tag interval
	// through it.
	eng *CoreCEngine
}

func (r *driverRegistry) AddDriver(config core.DriverConfig) error {
	return addDriverWithPhase(r, config, readPhase{})
}

// The initial driver and every tags-file replacement share the same
// validation, logging and protocol metrics, including during Init and Start.
func startDriver(r *driverRegistry, config core.DriverConfig) (core.Driver, error) {
	if err := validateTriggerTags(config); err != nil {
		return nil, err
	}
	driver, err := core.CreateDriver(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create driver %s: %w", config.Name, err)
	}

	// Inject Logger and Metrics when the driver implements
	// SetLogger/SetMetrics; otherwise the driver uses its internal defaults.
	if li, ok := driver.(loggerInjector); ok {
		li.SetLogger(log.DefaultLogger())
	}
	if mi, ok := driver.(metricsInjector); ok {
		// The engine's registry, not NoopMetrics: protocol-level driver
		// metrics (modbus exception codes, ...) flow to /metrics via the
		// core.DriverMetricsProvider role.
		mi.SetMetrics(core.Metrics(r.eng.stats.driverMetrics))
	}

	if err := driver.Init(r.eng.runtime.ctx, config); err != nil {
		return nil, fmt.Errorf("failed to init driver %s: %w", config.Name, err)
	}
	if err := driver.Start(r.eng.runtime.ctx); err != nil {
		return nil, fmt.Errorf("failed to start driver %s: %w", config.Name, err)
	}
	return driver, nil
}

func addDriverWithPhase(r *driverRegistry, config core.DriverConfig, phase readPhase) error {
	driver, err := startDriver(r, config)
	if err != nil {
		return err
	}

	// Failed starts leave the active driver and its watcher untouched.
	r.changeMu.Lock()
	defer r.changeMu.Unlock()
	r.stopTagFileWatcher(config.Name)

	r.eng.mu.Lock()
	// If a driver with the same name already exists (e.g. via direct API call),
	// remove it from the map now so concurrent callers don't see a stopping
	// driver. The actual Stop() happens after Unlock to avoid blocking the lock.
	var oldDriver core.Driver
	if d, exists := r.drivers[config.Name]; exists {
		oldDriver = d
		delete(r.drivers, config.Name)
		delete(r.tagIndexes, config.Name)
	}
	r.eng.mu.Unlock()

	// Stop the old driver outside the lock — it's already removed from the
	// map, so no concurrent caller can interact with it.
	if oldDriver != nil {
		// Do NOT pause the scheduler here: the old driver is already out
		// of the map, and a pause flag keyed by driver name would survive
		// into the new driver, silently stopping collection forever.
		cancelDriverTasks(r.eng.lifecycle.scheduler, config.Name, false)
		if err := oldDriver.Stop(); err != nil {
			slog.Error("failed to stop old driver on replacement", "name", config.Name, "error", err)
		}
	}

	r.installDriver(driver, config)
	r.scheduleDriverTags(config, phase)
	r.startTagFileWatcher(config)
	slog.Info("driver added", "name", config.Name, "type", config.Type, "tags", len(config.Tags))
	return nil
}

// installDriver publishes the instance, its revision and its encoding rules
// together, including for a tags-file rebuild with an unchanged driver name.
func (r *driverRegistry) installDriver(driver core.Driver, config core.DriverConfig) {
	revision := rand.Text()
	index := indexDriverTags(config.Tags)
	config.Tags = index.tags
	r.eng.mu.Lock()
	r.drivers[config.Name] = driver
	r.writeRevisions[config.Name] = revision
	r.tagIndexes[config.Name] = index
	r.driverConfigs[config.Name] = config
	r.eng.mu.Unlock()
}

func (r *driverRegistry) RemoveDriver(name string) error {
	r.changeMu.Lock()
	defer r.changeMu.Unlock()

	// Stop tag-file watcher first so it doesn't try to reload a
	// driver that's being removed.
	r.stopTagFileWatcher(name)

	r.eng.mu.Lock()
	driver, ok := r.drivers[name]
	if !ok {
		r.eng.mu.Unlock()
		return fmt.Errorf("driver not found: %s", name)
	}
	delete(r.drivers, name)
	delete(r.tagIndexes, name)
	delete(r.driverConfigs, name)
	delete(r.writeRevisions, name)
	r.eng.mu.Unlock()

	r.eng.writes.pacer.forget(name)

	// Evict the driver's cached values (see LatestCache.DeleteDriver).
	r.eng.processing.cache.DeleteDriver(name)

	if r.eng.lifecycle.scheduler != nil {
		// Remove all scheduler tasks for this driver so their goroutines
		// exit (not merely pause).
		r.eng.lifecycle.scheduler.RemoveDriverTasks(name)
	}
	return driver.Stop()
}

func (r *driverRegistry) GetDriver(name string) (core.Driver, bool) {
	r.eng.mu.RLock()
	defer r.eng.mu.RUnlock()
	d, ok := r.drivers[name]
	return d, ok
}

func (r *driverRegistry) ListDrivers() []core.DriverStatus {
	r.eng.mu.RLock()
	defer r.eng.mu.RUnlock()
	result := make([]core.DriverStatus, 0, len(r.drivers))
	for name, d := range r.drivers {
		status := d.Status()
		status.WriteRevision = r.writeRevisions[name]
		status.WriteRoute = d.Capabilities().EffectiveWriteRoute()
		status.CanWrite = status.WriteRoute != core.WriteRouteNone
		result = append(result, status)
	}
	return result
}

func (r *driverRegistry) scheduleDriverTags(config core.DriverConfig, phases ...readPhase) {
	if err := validateTriggerTags(config); err != nil {
		slog.Error("invalid trigger configuration", "driver", config.Name, "error", err)
		return
	}
	r.eng.mu.RLock()
	inst := r.drivers[config.Name]
	r.eng.mu.RUnlock()
	floor := driverMinInterval(inst)
	var phase readPhase
	if len(phases) > 0 && floor == 0 {
		phase = phases[0]
	}
	tasks := driverTasks(config, r.eng.lifecycle.defaultTagInterval, floor)
	for i := range tasks {
		if err := addScheduledTask(r.eng.lifecycle.scheduler, tasks[i], phase); err != nil {
			slog.Error("failed to add schedule task", "task", tasks[i].ID, "error", err)
		}
	}
}

// hasDriver reports whether a driver with the given name is registered.
func (r *driverRegistry) hasDriver(name string) bool {
	r.eng.mu.RLock()
	defer r.eng.mu.RUnlock()
	_, ok := r.drivers[name]
	return ok
}

// startDrivers initializes and starts all configured drivers.
func (r *driverRegistry) startDrivers(config *core.Config) error {
	phases := startupPhases(config, r.eng.lifecycle.defaultTagInterval)
	for i := range config.Drivers {
		delay, staggered := phases[config.Drivers[i].Name]
		phase := readPhase{delay: delay}
		if staggered && config.Global.Engine.PriorityReserve > 0 {
			phase.priority = r.eng.processing.dataBus.HighPriorityChannel()
		}
		if err := addDriverWithPhase(r, config.Drivers[i], phase); err != nil {
			slog.Error("failed to add driver", "name", config.Drivers[i].Name, "error", err)
			return fmt.Errorf("failed to add driver %s: %w", config.Drivers[i].Name, err)
		}
	}
	return nil
}

func (e *CoreCEngine) AddDriver(config core.DriverConfig) error {
	return e.driverReg.AddDriver(config)
}

func (e *CoreCEngine) RemoveDriver(name string) error {
	return e.driverReg.RemoveDriver(name)
}

func (e *CoreCEngine) GetDriver(name string) (core.Driver, bool) {
	return e.driverReg.GetDriver(name)
}

func (e *CoreCEngine) ListDrivers() []core.DriverStatus {
	return e.driverReg.ListDrivers()
}

// driverMinInterval returns the minimum collection interval a driver declares
// through the optional core.IntervalLimiter role, or 0 when the driver does not
// implement the role (or declares no meaningful floor).
func driverMinInterval(d core.Driver) time.Duration {
	limiter, ok := d.(core.IntervalLimiter)
	if !ok || limiter == nil {
		return 0
	}
	if floor := limiter.MinInterval(); floor > 0 {
		return floor
	}
	return 0
}
