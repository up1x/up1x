package tools

// Runs returns how many programs c has run.
func (c *Checker) Runs() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs
}

// FirstVersion is firstVersion, for tests.
var FirstVersion = firstVersion
