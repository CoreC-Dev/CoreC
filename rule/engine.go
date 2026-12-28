// Package rule provides the rule matching and routing engine for CoreC data points.
package rule

import (
	"sync"

	"github.com/CoreC-Dev/CoreC/core"
)

// Engine evaluates DataPoints against a priority-sorted list of rules.
type Engine struct {
	mu         sync.RWMutex
	rules      []core.Rule
	providers  map[string]core.RuleProvider
	subEngines map[string]*Engine // sub-rule groups
}

var _ core.RuleEngine = (*Engine)(nil)

// NewEngine creates a new rule engine.
func NewEngine() *Engine {
	return &Engine{
		providers:  make(map[string]core.RuleProvider),
		subEngines: make(map[string]*Engine),
	}
}

// AddProvider registers a rule provider for RULE-SET references.
func (e *Engine) AddProvider(p core.RuleProvider) {
	e.mu.Lock()
	e.providers[p.Name()] = p
	e.mu.Unlock()
}

// closer is an optional interface that rule providers may implement to
// stop background goroutines (e.g. FileProvider's reloadLoop).
type closer interface {
	Close()
}

// CloseProviders closes and removes all registered rule providers,
// stopping any background goroutines they started (e.g. reload loops).
// This should be called during engine Stop/Reload to prevent goroutine
// leaks.
func (e *Engine) CloseProviders() {
	e.mu.Lock()
	for name, p := range e.providers {
		if c, ok := p.(closer); ok {
			c.Close()
		}
		delete(e.providers, name)
	}
	e.mu.Unlock()
}

// ProviderCount returns the number of registered rule providers.
func (e *Engine) ProviderCount() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.providers)
}

// MatchResult contains the matched rule and resolved targets.
type MatchResult = core.RuleMatchResult

// Match returns matching rules in priority and configuration order, up to
// and including the first terminal match, or nil if there are no matches.
// Even a guaranteed miss has per-rule statistics; visit each reached rule
// once in order, skipping only its expression when the guard rejects it.
func (e *Engine) Match(point core.DataPoint) []*MatchResult {
	e.mu.RLock()
	defer e.mu.RUnlock()

	var ctx matchContext
	var results []*MatchResult
	for _, r := range e.rules {
		var matched bool
		if w, ok := r.(*ruleWrapper); ok {
			matched = w.match(&point, &ctx)
		} else {
			matched = r.Match(point)
		}
		if !matched {
			continue
		}
		targets := r.Targets()
		if len(targets) == 0 && r.Target() != "" {
			targets = []string{r.Target()}
		}
		results = append(results, &MatchResult{Rule: r, Targets: targets, Transform: r.Transform()})
		if !r.Continue() {
			break
		}
	}
	return results
}
