package core

// RBClock is the logical clock for RedBlue consistency.
// Blue tracks per-site shadow operation counts.
// Red is the global counter for red shadow operations.
type RBClock struct {
	Blue map[string]uint64 `json:"blue,omitempty"`
	Red  uint64            `json:"red,omitempty"`
}

// Clone returns a deep copy of the clock.
func (c RBClock) Clone() RBClock {
	blue := make(map[string]uint64, len(c.Blue))
	for k, v := range c.Blue {
		blue[k] = v
	}
	return RBClock{
		Blue: blue,
		Red:  c.Red,
	}
}

// EnsureSites pre-populates Blue with 0-valued entries for each site.
func (c *RBClock) EnsureSites(siteIDs []string) {
	if c.Blue == nil {
		c.Blue = make(map[string]uint64, len(siteIDs))
	}
	for _, id := range siteIDs {
		if _, ok := c.Blue[id]; !ok {
			c.Blue[id] = 0
		}
	}
}

// BlueAt returns Blue[site], defaulting to 0 for missing entries.
func (c RBClock) BlueAt(site string) uint64 {
	if c.Blue == nil {
		return 0
	}
	return c.Blue[site]
}

// SetBlue sets Blue[site] to ts.
func (c *RBClock) SetBlue(site string, ts uint64) {
	if c.Blue == nil {
		c.Blue = make(map[string]uint64)
	}
	c.Blue[site] = ts
}

// MergeMax sets c to entry-wise max(c, other).
func (c *RBClock) MergeMax(other RBClock) {
	if c.Blue == nil {
		c.Blue = make(map[string]uint64, len(other.Blue))
	}
	for k, v := range other.Blue {
		if cur, ok := c.Blue[k]; !ok || v > cur {
			c.Blue[k] = v
		}
	}
	if other.Red > c.Red {
		c.Red = other.Red
	}
}

// IncrementBlue increments Blue[site] by 1.
func (c *RBClock) IncrementBlue(site string) {
	c.SetBlue(site, c.BlueAt(site)+1)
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
