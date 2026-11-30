package core

// IngestPreviewer parses one sample with the same semantics as transport ingress.
// Implementations must be side-effect-free: no connections, publishing, live
// engine access, or configuration mutation. Parser settings are read-only.
type IngestPreviewer interface {
	PreviewIngest(parserSettings map[string]any, payload []byte, topic string) (DataPoint, error)
}
