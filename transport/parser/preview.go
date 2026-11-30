package parser

import "github.com/CoreC-Dev/CoreC/core"

// Previewer implements offline ingress parsing without constructing a transport.
type Previewer struct{}

var _ core.IngestPreviewer = Previewer{}

func (Previewer) PreviewIngest(parserSettings map[string]any, payload []byte, topic string) (core.DataPoint, error) {
	p, err := New(map[string]any{"parser": parserSettings})
	if err != nil {
		return core.DataPoint{}, err
	}
	return p.Parse(payload, topic)
}
