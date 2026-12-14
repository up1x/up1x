package run

// HasMask reports whether the Invoker keeps a mask for the Run named name.
func (iv *Invoker) HasMask(name string) bool {
	iv.mu.Lock()
	defer iv.mu.Unlock()
	return iv.maskers[name] != nil
}
