package engine

// HoldResidentStop runs f while no Resident stop can begin, so a check in f
// that the Resident is On still holds when f's writes commit. Only a stop
// leaves On. f must not begin a stop.
func (e *Engine) HoldResidentStop(f func() error) error {
	e.residentStopMu.Lock()
	defer e.residentStopMu.Unlock()
	return f()
}
