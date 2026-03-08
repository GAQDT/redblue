package core

// Color marks whether an operation is eventually-consistent (blue)
// or must be globally serialized (red).
type Color string

const (
	Blue Color = "blue"
	Red  Color = "red"
)

// ApplyFn mutates a replica's state dict using a payload dict.
type ApplyFn func(state, payload map[string]interface{})

// ShadowOp is the replicable unit: name + color + payload + how to apply it.
type ShadowOp struct {
	Name    string
	Color   Color
	Payload map[string]interface{}
	Fn      ApplyFn
}

func (s ShadowOp) Apply(state map[string]interface{}) {
	s.Fn(state, s.Payload)
}

// LogEntry records one operation for display.
type LogEntry struct {
	Site         string
	OriginalOp   string
	GeneratorMsg string
	ShadowName   string
	Color        Color
}
