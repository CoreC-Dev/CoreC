package route

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/CoreC-Dev/CoreC/core"
)

// maxPreviewCases bounds one batch: enough to cover equality, thresholds and
// quality edges without turning the preview into a load test.
const maxPreviewCases = 20

// previewBatchRequest is the body of POST /rules/preview/batch. Each case is a
// full DataPoint plus an optional expectation, so the caller (a person or a
// model) states what it believes the expression should do and gets the actual
// verdict back per case instead of a single boolean.
type previewBatchRequest struct {
	Match string             `json:"match"`
	Cases []previewBatchCase `json:"cases"`
}

type previewBatchCase struct {
	Point    core.DataPoint `json:"point"`
	Expected *bool          `json:"expected,omitempty"`
}

type previewBatchResult struct {
	Index    int    `json:"index"`
	Matched  bool   `json:"matched"`
	Expected *bool  `json:"expected,omitempty"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
}

type previewBatchResponse struct {
	// CompileError is reported once, separately from per-case evaluation
	// errors. It is never inferred from repeated error text.
	CompileError string               `json:"compile_error,omitempty"`
	Results      []previewBatchResult `json:"results"`
	Errors       int                  `json:"errors"`
}

// previewRuleBatch trial-runs one match expression against several sample data
// points in the scratch engine. The active rule set is never touched.
func previewRuleBatch(w http.ResponseWriter, r *http.Request) {
	var req previewBatchRequest
	if err := json.NewDecoder(limitedBody(r).Body).Decode(&req); err != nil {
		renderError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if req.Match == "" {
		renderError(w, r, http.StatusBadRequest, "match is required")
		return
	}
	if len(req.Cases) == 0 {
		renderError(w, r, http.StatusBadRequest, "cases must contain at least one sample")
		return
	}
	if len(req.Cases) > maxPreviewCases {
		renderError(w, r, http.StatusBadRequest, "cases is limited to 20 samples")
		return
	}

	previewer, ok := getEngine().(core.RuleBatchPreviewer)
	if !ok {
		renderError(w, r, http.StatusNotImplemented, "batch rule preview not supported by this engine")
		return
	}

	points := make([]core.DataPoint, len(req.Cases))
	for i := range req.Cases {
		points[i] = req.Cases[i].Point
	}
	results, compileErr := previewer.PreviewRuleBatch(req.Match, points)
	resp := previewBatchResponse{Results: make([]previewBatchResult, 0, len(req.Cases))}
	if compileErr != nil {
		resp.CompileError = compileErr.Error()
		resp.Errors = len(req.Cases)
		for i := range req.Cases {
			resp.Results = append(resp.Results, previewBatchResult{
				Index: i, Expected: req.Cases[i].Expected,
			})
		}
	} else {
		if len(results) != len(req.Cases) {
			renderError(w, r, http.StatusInternalServerError, "batch rule preview returned a mismatched result count")
			return
		}
		for i := range req.Cases {
			c, result := &req.Cases[i], results[i]
			res := previewBatchResult{Index: i, Matched: result.Matched, Expected: c.Expected}
			switch {
			case result.Err != nil:
				res.Error = result.Err.Error()
				resp.Errors++
			case c.Expected != nil && *c.Expected != result.Matched:
				// A disagreeing case is a result, not a failure: the caller asked
				// what the expression does, and it answered.
				res.OK = false
			default:
				res.OK = true
			}
			resp.Results = append(resp.Results, res)
		}
	}

	slog.Info("rule batch preview evaluated",
		"cases", len(req.Cases),
		"errors", resp.Errors,
		"compile_error", resp.CompileError != "")

	render(w, r, http.StatusOK, resp)
}
