package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
)

// envVarRe matches ${ENV_VAR} placeholders in YAML data. Variable names
// must start with a letter or underscore and contain only alphanumeric
// characters and underscores, matching the common environment variable
// naming convention.
var envVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnvVars replaces ${ENV_VAR} placeholders via parse → expand
// string leaves → re-marshal, so values are typed/escaped by the YAML
// encoder.
//
// Type inference is preserved: a value like ${PORT} with PORT=502 is
// converted to the integer 502 (not the string "502") so that YAML fields
// expecting numeric types receive the correct type.
//
// Unset variables remain literal. Credentials also retain a reference to
// an empty variable so validation can identify it without disclosing values.
func expandEnvVars(data []byte) ([]byte, error) {
	// Fast path: skip if no placeholder pattern is present.
	if !strings.Contains(string(data), "${") {
		return data, nil
	}

	// Parse YAML into a generic tree. Placeholders are treated as plain
	// string scalars by the YAML parser — they cannot inject YAML
	// structure at this stage.
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse YAML for env var expansion: %w", yamlDiagnostic(err))
	}

	// Recursively expand env vars in all string leaf values, with type
	// inference to preserve YAML scalar types (int, float, bool).
	raw = expandEnvInTree(raw, "")

	// Re-marshal the expanded tree back to YAML bytes. The YAML encoder
	// properly quotes/escapes values containing special characters,
	// preventing injection.
	expanded, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to re-marshal YAML after env var expansion: %w", err)
	}

	return expanded, nil
}

// Credentials are opaque strings, even when they look like numbers or
// booleans. Match header names case-insensitively as HTTP does.
func credentialKey(key string) bool {
	switch strings.ToLower(key) {
	case "secret", "password", "smtp-pass", "command-secret", "command-forward-secret", "webhook-secret", "webhook-url",
		"authorization", "proxy-authorization", "x-webhook-secret", "x-api-key", "headers":
		return true
	}
	return false
}

// validateCredential never includes the complete scalar in an error: the
// reference can be embedded between literals or other expanded secrets.
func validateCredential(path, value string) error {
	if match := envVarRe.FindStringSubmatch(value); match != nil {
		return fmt.Errorf("%s: unresolved environment variable %s; set it to a non-empty value before starting CoreC", path, match[1])
	}
	if strings.Contains(value, "${") {
		return fmt.Errorf("%s: invalid environment reference; use ${ENV_VAR}", path)
	}
	return nil
}

func validateSettingsCredentials(section string, index int, settings map[string]any) error {
	for key, value := range settings {
		if !credentialKey(key) {
			continue
		}
		path := fmt.Sprintf("%s[%d].settings.%s", section, index, key)
		if text, ok := value.(string); ok {
			if err := validateCredential(path, text); err != nil {
				return err
			}
		}
		if headers, ok := value.(map[string]any); ok && key == "headers" {
			for name, header := range headers {
				if text, ok := header.(string); ok && credentialKey(name) {
					if err := validateCredential(path+"."+name, text); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// expandEnvInTree expands only string leaves, never mapping keys.
func expandEnvInTree(v any, key string) any {
	switch val := v.(type) {
	case string:
		if !strings.Contains(val, "${") {
			return val
		}
		credential := credentialKey(key)
		expanded := envVarRe.ReplaceAllStringFunc(val, func(match string) string {
			name := match[2 : len(match)-1]
			value, ok := os.LookupEnv(name)
			if !ok || (credential && (strings.TrimSpace(value) == "" || envVarRe.MatchString(value))) {
				return match
			}
			return value
		})
		if credential {
			return expanded
		}
		return inferYamlScalar(expanded)
	case map[string]any:
		for k, vv := range val {
			val[k] = expandEnvInTree(vv, k)
		}
		return val
	case []any:
		for i, vv := range val {
			val[i] = expandEnvInTree(vv, key)
		}
		return val
	default:
		return v
	}
}

// inferYamlScalar attempts to convert a string to its YAML scalar
// equivalent (int, float, bool, or nil) to preserve type inference
// after env var expansion. Strings that do not match any scalar type
// are returned unchanged.
func inferYamlScalar(s string) any {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	// YAML 1.2 core schema: true/false in any case.
	switch s {
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	case "null", "Null", "NULL", "~":
		return nil
	}
	return s
}
