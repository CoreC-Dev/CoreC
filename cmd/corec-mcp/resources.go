package main

import (
	"encoding/json"
	"net/url"
	"strings"
)

// MCP resources and prompts this adapter publishes.
//
// Resources are read-only views a client can attach to a conversation without
// calling a tool: the configuration projection and the diagnosis snapshot of a
// named subject. Both are fetched from the same REST endpoints the tools use,
// so no second data path exists.
//
// Prompts are starting points for a client's own UI; they carry no authority
// and the model still acts only through tools.

const (
	resourceConfigProjection = "corec://config/projection"
	resourceDiagnostics      = "corec://diagnostics/snapshot"
	promptDiagnoseNoData     = "diagnose_no_data"
)

type mcpResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

func (s *server) resourceList() []mcpResource {
	return []mcpResource{
		{
			URI:         resourceConfigProjection,
			Name:        "Configuration projection",
			Description: "Active CoreC configuration with structure intact and credentials replaced by placeholders.",
			MimeType:    "application/json",
		},
		{
			URI:         resourceDiagnostics,
			Name:        "Diagnostics snapshot",
			Description: "Bounded evidence bundle for one driver, transport or tag: statuses, alerts, dead letters, write history.",
			MimeType:    "application/json",
		},
	}
}

type resourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
}

// readResource answers resources/read. The diagnostics resource takes an
// optional query (driver=, transport=, tag=, since=, until=, include=, limit=)
// so one resource can describe a specific subject.
func (s *server) readResource(req rpcRequest) any {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.URI == "" {
		return s.fail(req.ID, codeInvalidParams, "resources/read requires a uri")
	}

	base, query := splitResourceURI(p.URI)
	var path string
	switch base {
	case resourceConfigProjection:
		path = "/configs/projection?scope=all"
		if query != "" {
			path = "/configs/projection?" + query
		}
	case resourceDiagnostics:
		path = "/diagnostics/snapshot"
		if query != "" {
			path = path + "?" + query
		}
	default:
		return s.fail(req.ID, codeInvalidParams, "unknown resource: "+p.URI)
	}

	text, isErr := s.get(path)
	if isErr {
		return s.fail(req.ID, codeInternalError, text)
	}
	return s.ok(req.ID, map[string]any{
		"contents": []resourceContent{{
			URI:      p.URI,
			MimeType: "application/json",
			Text:     text,
		}},
	})
}

// splitResourceURI separates "corec://x/y?driver=plc1" into the base and its
// query, without interpreting the query itself.
func splitResourceURI(uri string) (base, query string) {
	if before, after, ok := strings.Cut(uri, "?"); ok {
		return before, after
	}
	return uri, ""
}

type mcpPromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

type mcpPrompt struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Arguments   []mcpPromptArgument `json:"arguments,omitempty"`
}

func promptCatalog() []mcpPrompt {
	return []mcpPrompt{{
		Name:        promptDiagnoseNoData,
		Description: "Investigate why one driver has stopped producing data: collect the snapshot, separate confirmed facts from hypotheses, and name the next checks.",
		Arguments: []mcpPromptArgument{{
			Name:        "driver",
			Description: "driver name to investigate",
			Required:    true,
		}},
	}}
}

// getPrompt answers prompts/get. The text asks for the same evidence discipline
// the dashboard's diagnosis panel enforces: cite evidence ids, never invent.
func (s *server) getPrompt(req rpcRequest) any {
	var p struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
		return s.fail(req.ID, codeInvalidParams, "prompts/get requires a name")
	}
	if p.Name != promptDiagnoseNoData {
		return s.fail(req.ID, codeInvalidParams, "unknown prompt: "+p.Name)
	}
	driver := strings.TrimSpace(p.Arguments["driver"])
	if driver == "" {
		return s.fail(req.ID, codeInvalidParams, "the diagnose_no_data prompt requires a driver argument")
	}

	text := "Diagnose why driver " + driver + " is not producing data.\n" +
		"1. Read the resource " + resourceDiagnostics + "?driver=" + url.QueryEscape(driver) + " and list the evidence ids it contains.\n" +
		"2. Report confirmed facts, each citing at least one of those evidence ids. Do not state anything the evidence does not support.\n" +
		"3. List plausible causes with the evidence for and against each.\n" +
		"4. List what is still unknown and the concrete next check for each gap.\n" +
		"Do not propose restarting, pausing, resuming or writing to a device."

	return s.ok(req.ID, map[string]any{
		"description": "Diagnose a driver with no data",
		"messages": []map[string]any{{
			"role":    "user",
			"content": map[string]any{"type": "text", "text": text},
		}},
	})
}
