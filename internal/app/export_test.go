package app

// WaitForInitialRefreshForTest blocks until the finite startup refresh work has
// returned, so tests that replace pool state cannot race the boot-time refresh.
// Long-running maintenance and log loops are intentionally outside this group.
func (a *App) WaitForInitialRefreshForTest() {
	if a != nil {
		a.initialRefreshWG.Wait()
	}
}
