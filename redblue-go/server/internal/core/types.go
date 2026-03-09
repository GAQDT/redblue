package core

// VectorClock maps site-ID → logical timestamp.
// A zero entry is equivalent to the site not existing in the map.
type VectorClock map[string]uint64

// Clone returns a deep copy of the vector clock.
func (vc VectorClock) Clone() VectorClock {
	c := make(VectorClock, len(vc))
	for k, v := range vc {
		c[k] = v
	}
	return c
}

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
