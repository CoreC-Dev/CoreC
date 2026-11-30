package route

import (
	"net"
	"net/url"
	"sort"
	"strings"
)

type projectionSettingKind uint8

const (
	projectionString projectionSettingKind = iota + 1
	projectionNumber
	projectionBool
	projectionEndpoint
	projectionSecret
	projectionParser
)

type projectionSettingsSchema map[string]projectionSettingKind

func settingSchema(groups map[projectionSettingKind]string) projectionSettingsSchema {
	out := projectionSettingsSchema{}
	for kind, keys := range groups {
		for key := range strings.FieldsSeq(keys) {
			out[key] = kind
		}
	}
	return out
}

func driverProjectionSchema(kind string) projectionSettingsSchema {
	var fields map[projectionSettingKind]string
	switch kind {
	case "modbus-tcp", "modbus-rtuovertcp", "modbus-udp", "modbus-rtuoverudp", "modbus-tls":
		fields = map[projectionSettingKind]string{
			projectionEndpoint: "host",
			projectionNumber:   "port slave-id retry max-reconnect-failures",
			projectionString:   "timeout reconnect-interval reconnect-max-interval",
		}
		if kind == "modbus-tls" {
			fields[projectionSecret] = "cert-file key-file ca-file"
		}
	case "modbus-rtu":
		fields = map[projectionSettingKind]string{
			projectionString: "serial-device parity timeout reconnect-interval reconnect-max-interval",
			projectionNumber: "baud-rate data-bits stop-bits slave-id retry max-reconnect-failures",
		}
	case "opcua":
		fields = map[projectionSettingKind]string{
			projectionEndpoint: "endpoint",
			projectionString:   "security-policy security-mode timeout subscription-interval mode reconnect-interval reconnect-max-interval",
			projectionNumber:   "subscription-buffer max-batch-size max-reconnect-failures",
			projectionSecret:   "username password cert-file key-file",
		}
	case "s7":
		fields = map[projectionSettingKind]string{
			projectionEndpoint: "host",
			projectionNumber:   "port rack slot max-reconnect-failures",
			projectionString:   "timeout idle-timeout reconnect-interval reconnect-max-interval",
		}
	}
	return settingSchema(fields)
}

func transportProjectionSchema(kind string) projectionSettingsSchema {
	switch kind {
	case "mqtt":
		return settingSchema(map[projectionSettingKind]string{
			projectionEndpoint: "broker",
			projectionString:   "client-id topic-template command-topic command-forward-topic command-max-skew data-topic keep-alive connect-timeout connect-retry-interval subscribe-timeout publish-timeout disconnect-quiesce will-topic",
			projectionNumber:   "qos will-qos",
			projectionBool:     "retained command-strict-replay auto-reconnect clean-session connect-retry will-retain",
			projectionSecret:   "username password command-secret command-forward-secret tls-cert-file tls-key-file tls-ca-file will-payload",
			projectionParser:   "parser",
		})
	case "http":
		return settingSchema(map[projectionSettingKind]string{
			projectionEndpoint: "url webhook-addr",
			projectionString:   "method timeout idle-conn-timeout webhook-path",
			projectionNumber:   "max-idle-conns max-idle-conns-per-host",
			projectionSecret:   "headers webhook-secret tls-cert-file tls-key-file",
			projectionParser:   "parser",
		})
	case "notify":
		return settingSchema(map[projectionSettingKind]string{
			projectionEndpoint: "url smtp-host",
			projectionString:   "channel cooldown method",
			projectionNumber:   "smtp-port",
			projectionSecret:   "webhook-url headers smtp-user smtp-pass from to template body-template subject body",
		})
	default:
		return nil
	}
}

func parserProjectionSchema() projectionSettingsSchema {
	return settingSchema(map[projectionSettingKind]string{
		projectionString: "type driver tag value data-type group device timestamp timestamp-format",
		projectionNumber: "tag-from-topic",
	})
}

// Unknown plugin fields and unexpected value shapes never enter the projection.
// Credential-bearing containers are replaced as a whole, including stringified headers.
func projectSettings(in map[string]any, schema projectionSettingsSchema, path string, redacted *[]string) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := map[string]any{}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		v := in[key]
		childPath := path + "." + key
		kind := schema[key]
		switch kind {
		case projectionSecret:
			out[key] = secretPlaceholder(v)
			*redacted = append(*redacted, childPath)
		case projectionParser:
			if nested, ok := v.(map[string]any); ok {
				out[key] = projectSettings(nested, parserProjectionSchema(), childPath, redacted)
			} else {
				*redacted = append(*redacted, childPath)
			}
		case projectionEndpoint:
			if text, ok := v.(string); ok {
				out[key] = projectionEndpointValue(text)
				if out[key] == text {
					continue
				}
			}
			*redacted = append(*redacted, childPath)
		default:
			if publicSettingValue(v, kind) {
				out[key] = v
			} else {
				*redacted = append(*redacted, childPath)
			}
		}
	}
	return out
}

func publicSettingValue(v any, kind projectionSettingKind) bool {
	switch kind {
	case projectionString:
		_, ok := v.(string)
		return ok
	case projectionBool:
		_, ok := v.(bool)
		return ok
	case projectionNumber:
		switch v.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return true
		}
	}
	return false
}

// Endpoints expose only a scheme and host. Userinfo, paths, queries and fragments
// may all carry credentials; malformed endpoints are never echoed back.
func projectionEndpointValue(text string) string {
	if text == "" {
		return ""
	}
	candidate := text
	hasScheme := strings.Contains(text, "://")
	if !hasScheme {
		candidate = "//" + text
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" || u.Opaque != "" || !safeEndpointHost(u.Hostname()) {
		return secretSetPlaceholder
	}
	if hasScheme {
		return u.Scheme + "://" + u.Host
	}
	return u.Host
}

func safeEndpointHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if host == "" {
		return false
	}
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return false
		}
	}
	return true
}
