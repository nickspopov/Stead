package engine

// KernelPIDs maps live kernel pids to their conversation ids. ok is false while
// a kernel start or eviction holds kernelMu, as in KernelState.
func (e *Engine) KernelPIDs() (pids map[int]string, ok bool) {
	if !e.kernelMu.TryLock() {
		return nil, false
	}
	defer e.kernelMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	pids = map[int]string{}
	for id, s := range e.sessions {
		if s.kernel != nil {
			pids[s.kernel.PID()] = id
		}
	}
	return pids, true
}
