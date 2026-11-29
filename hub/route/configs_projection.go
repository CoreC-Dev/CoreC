package route

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/CoreC-Dev/CoreC/core"
)

// configProjectionSchemaVersion identifies the projection payload shape. It is
// bumped whenever a field is added, removed, or renamed, so consumers can
// reject a payload they do not understand.
const configProjectionSchemaVersion = "1"

// Placeholders substituted for secret values in a projection. The value never
// appears; only whether one is configured.
const (
	secretSetPlaceholder   = "<secret:set>"
	secretUnsetPlaceholder = "<secret:unset>"
)

// secretKeyFragments are matched case-insensitively against setting keys. A
// key containing any fragment has its value replaced by a placeholder at any
// nesting depth, so driver/transport settings (free-form maps) cannot leak a
// credential through a key this file does not enumerate.
var secretKeyFragments = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"credential",
	"api-key",
	"apikey",
	"api_key",
	"private-key",
	"private_key",
	"client-key",
	"client_key",
	"access-key",
	"access_key",
	"auth",
	"bearer",
	"hmac",
	"cookie",
}

// configProjection is a secret-free view of the active configuration: the
// structure an operator needs to reason about drivers, transports and rules,
// with every secret replaced by a placeholder and named in redacted.
type configProjection struct {
	SchemaVersion string                `json:"schema_version"`
	CapturedAt    time.Time             `json:"captured_at"`
	ConfigDigest  string                `json:"config_digest"`
	Scope         string                `json:"scope"`
	Redacted      []string              `json:"redacted"`
	Global        *globalProjection     `json:"global,omitempty"`
	Drivers       []driverProjection    `json:"drivers,omitempty"`
	Transports    []transportProjection `json:"transports,omitempty"`
	Rules         []ruleProjection      `json:"rules,omitempty"`
}

type globalProjection struct {
	LogLevel  string           `json:"log_level"`
	LogFormat string           `json:"log_format,omitempty"`
	Node      nodeProjection   `json:"node"`
	API       apiProjection    `json:"api"`
	Engine    engineProjection `json:"engine"`
}

type nodeProjection struct {
	ID   string `json:"id,omitempty"`
	Role string `json:"role,omitempty"`
}

type apiProjection struct {
	Listen         string   `json:"listen"`
	SecretSet      bool     `json:"secret_set"`
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
	TLSEnabled     bool     `json:"tls_enabled"`
}

type engineProjection struct {
	DataBusSize        int    `json:"data_bus_size,omitempty"`
	Workers            int    `json:"workers,omitempty"`
	DefaultTagInterval string `json:"default_tag_interval,omitempty"`
	StaleThreshold     string `json:"stale_threshold,omitempty"`
	WriteRetryCount    int    `json:"write_retry_count,omitempty"`
}

type driverProjection struct {
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Settings map[string]any  `json:"settings,omitempty"`
	Tags     []tagProjection `json:"tags,omitempty"`
}

type tagProjection struct {
	Name     string  `json:"name"`
	Address  string  `json:"address"`
	Type     string  `json:"type"`
	Group    string  `json:"group,omitempty"`
	Interval string  `json:"interval,omitempty"`
	Scale    float64 `json:"scale,omitempty"`
	Offset   float64 `json:"offset,omitempty"`
	DeadBand float64 `json:"deadband,omitempty"`
	Protect  string  `json:"protect,omitempty"`
}

type transportProjection struct {
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Settings      map[string]any `json:"settings,omitempty"`
	BatchSize     int            `json:"batch_size,omitempty"`
	FlushInterval string         `json:"flush_interval,omitempty"`
	RetryCount    int            `json:"retry_count,omitempty"`
	Fallback      string         `json:"fallback,omitempty"`
}

type ruleProjection struct {
	Name      string               `json:"name"`
	Match     string               `json:"match"`
	Action    string               `json:"action"`
	Target    string               `json:"target,omitempty"`
	Targets   []string             `json:"targets,omitempty"`
	Priority  int                  `json:"priority,omitempty"`
	Continue  bool                 `json:"continue,omitempty"`
	Transform *transformProjection `json:"transform,omitempty"`
}

// transformProjection carries the transform fields a reader needs to follow a
// rule. It is an explicit allowlist: the config struct's yaml tags are not the
// wire contract, and a future transform field stays invisible until added here.
type transformProjection struct {
	Expression string `json:"expression"`
	TagRename  string `json:"tag_rename,omitempty"`
}

// getConfigProjection serves GET /configs/projection: the active configuration
// with every secret replaced by a placeholder. scope limits the response to
// global, drivers, transports, rules, or all (the default); name narrows the
// selected collections to a single entity. Unknown scope values are rejected
// so a typo cannot silently return the full structure.
func getConfigProjection(w http.ResponseWriter, r *http.Request) {
	if GetConfigFunc == nil {
		renderError(w, r, http.StatusServiceUnavailable, "no active configuration")
		return
	}
	cfg := GetConfigFunc()
	if cfg == nil {
		renderError(w, r, http.StatusServiceUnavailable, "no active configuration")
		return
	}

	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "all", "global", "drivers", "transports", "rules":
	default:
		renderError(w, r, http.StatusBadRequest, "scope must be one of all, global, drivers, transports, rules")
		return
	}

	proj, err := buildConfigProjection(cfg, scope, r.URL.Query().Get("name"))
	if err != nil {
		renderInternalError(w, r, err)
		return
	}
	render(w, r, http.StatusOK, proj)
}

// buildConfigProjection projects cfg into its secret-free view. It returns an
// error only when the digest cannot be computed; every other field is built
// from explicit allowlists, so a new config field is invisible until it is
// added here.
func buildConfigProjection(cfg *core.Config, scope, name string) (configProjection, error) {
	digest, err := configDigest(cfg)
	if err != nil {
		return configProjection{}, err
	}

	proj := configProjection{
		SchemaVersion: configProjectionSchemaVersion,
		CapturedAt:    time.Now().UTC(),
		ConfigDigest:  digest,
		Scope:         scope,
		Redacted:      []string{},
	}

	wantGlobal := scope == "all" || scope == "global"
	wantDrivers := scope == "all" || scope == "drivers"
	wantTransports := scope == "all" || scope == "transports"
	wantRules := scope == "all" || scope == "rules"

	if wantGlobal {
		proj.Global = projectGlobal(cfg, &proj.Redacted)
	}
	if wantDrivers {
		for i := range cfg.Drivers {
			d := &cfg.Drivers[i]
			if name != "" && d.Name != name {
				continue
			}
			proj.Drivers = append(proj.Drivers, projectDriver(d, &proj.Redacted))
		}
	}
	if wantTransports {
		for i := range cfg.Transports {
			t := &cfg.Transports[i]
			if name != "" && t.Name != name {
				continue
			}
			proj.Transports = append(proj.Transports, projectTransport(t, &proj.Redacted))
		}
	}
	if wantRules {
		for i := range cfg.Rules {
			rl := &cfg.Rules[i]
			if name != "" && rl.Name != name {
				continue
			}
			proj.Rules = append(proj.Rules, projectRule(rl))
		}
	}

	return proj, nil
}

func projectGlobal(cfg *core.Config, redacted *[]string) *globalProjection {
	g := &globalProjection{
		LogLevel:  cfg.Global.LogLevel,
		LogFormat: cfg.Global.LogFormat,
		Node: nodeProjection{
			ID:   cfg.Node.ID,
			Role: cfg.Node.Role,
		},
		API: apiProjection{
			Listen:         cfg.Global.API.Listen,
			SecretSet:      cfg.Global.API.Secret != "",
			AllowedOrigins: append([]string(nil), cfg.Global.API.AllowedOrigins...),
			TLSEnabled:     cfg.Global.API.TLSCert != "" || cfg.Global.API.TLSKey != "",
		},
		Engine: engineProjection{
			DataBusSize:        cfg.Global.Engine.DataBusSize,
			Workers:            cfg.Global.Engine.Workers,
			DefaultTagInterval: cfg.Global.Engine.DefaultTagInterval,
			StaleThreshold:     cfg.Global.Engine.StaleThreshold,
			WriteRetryCount:    cfg.Global.Engine.WriteRetryCount,
		},
	}
	*redacted = append(*redacted, "global.api.secret")
	return g
}

func projectDriver(d *core.DriverConfig, redacted *[]string) driverProjection {
	base := "drivers[" + d.Name + "]"
	p := driverProjection{
		Name:     d.Name,
		Type:     d.Type,
		Settings: maskSettings(d.Settings, base+".settings", redacted),
	}
	for i := range d.Tags {
		t := &d.Tags[i]
		p.Tags = append(p.Tags, tagProjection{
			Name:     t.Name,
			Address:  t.Address,
			Type:     t.Type,
			Group:    t.Group,
			Interval: t.Interval,
			Scale:    t.Scale,
			Offset:   t.Offset,
			DeadBand: t.DeadBand,
			Protect:  t.Protect,
		})
	}
	return p
}

func projectTransport(t *core.TransportConfig, redacted *[]string) transportProjection {
	base := "transports[" + t.Name + "]"
	return transportProjection{
		Name:          t.Name,
		Type:          t.Type,
		Settings:      maskSettings(t.Settings, base+".settings", redacted),
		BatchSize:     t.BatchSize,
		FlushInterval: t.FlushInterval,
		RetryCount:    t.RetryCount,
		Fallback:      t.Fallback,
	}
}

func projectRule(r *core.RuleConfig) ruleProjection {
	p := ruleProjection{
		Name:     r.Name,
		Match:    r.Match,
		Action:   r.Action,
		Target:   r.Target,
		Targets:  append([]string(nil), r.Targets...),
		Priority: r.Priority,
		Continue: r.Continue,
	}
	if r.Transform != nil {
		p.Transform = &transformProjection{
			Expression: r.Transform.Expression,
			TagRename:  r.Transform.TagRename,
		}
	}
	return p
}

// maskSettings returns a copy of in with secret-keyed values replaced. Keys are
// visited in sorted order so redacted is deterministic.
func maskSettings(in map[string]any, path string, redacted *[]string) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		childPath := path + "." + k
		if isSecretKey(k) {
			out[k] = secretPlaceholder(in[k])
			*redacted = append(*redacted, childPath)
			continue
		}
		out[k] = maskValue(in[k], childPath, redacted)
	}
	return out
}

// maskValue recurses through the generic YAML shapes so secrets nested in maps
// and lists are masked too.
func maskValue(v any, path string, redacted *[]string) any {
	switch t := v.(type) {
	case map[string]any:
		return maskSettings(t, path, redacted)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = maskValue(t[i], fmt.Sprintf("%s[%d]", path, i), redacted)
		}
		return out
	default:
		return v
	}
}

func isSecretKey(key string) bool {
	k := strings.ToLower(key)
	for _, fragment := range secretKeyFragments {
		if strings.Contains(k, fragment) {
			return true
		}
	}
	return false
}

// secretPlaceholder reports whether a value is configured without revealing it.
func secretPlaceholder(v any) string {
	switch t := v.(type) {
	case nil:
		return secretUnsetPlaceholder
	case string:
		if t == "" {
			return secretUnsetPlaceholder
		}
		return secretSetPlaceholder
	default:
		return secretSetPlaceholder
	}
}

// configDigest hashes the complete configuration, secrets included, so two
// projections can be compared for "same configuration" without either
// revealing a value. encoding/json sorts map keys, making the digest stable.
func configDigest(cfg *core.Config) (string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("digest configuration: %w", err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
