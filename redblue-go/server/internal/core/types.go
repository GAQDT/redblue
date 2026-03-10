package core

// RBClock: <b1, b2,... bn, r>
type RBClock struct {
	Blue map[string]uint64 `json:"blue,omitempty"`
	Red  uint64            `json:"red,omitempty"`
}

// deep clone of RBClock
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

// insert 0-valued entries for each site, if not already present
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

// get Blue[site] or 0 if absent
func (c RBClock) BlueAt(site string) uint64 {
	if c.Blue == nil {
		return 0
	}
	return c.Blue[site]
}

// set Blue[site] to ts
func (c *RBClock) SetBlue(site string, ts uint64) {
	if c.Blue == nil {
		c.Blue = make(map[string]uint64)
	}
	c.Blue[site] = ts
}

// merge for vector clocks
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

func (c *RBClock) IncrementBlue(site string) {
	c.SetBlue(site, c.BlueAt(site)+1)
}

type Color string

const (
	Blue Color = "blue"
	Red  Color = "red"
)

// shadow op to the replica
type ApplyFn func(state, payload map[string]interface{})

// unit op for shadow
type ShadowOp struct {
	Name    string
	Color   Color
	Payload map[string]interface{}
	Fn      ApplyFn
}

func (s ShadowOp) Apply(state map[string]interface{}) {
	s.Fn(state, s.Payload)
}

// records operation for display
type LogEntry struct {
	Site         string
	OriginalOp   string
	GeneratorMsg string
	ShadowName   string
	Color        Color
}
