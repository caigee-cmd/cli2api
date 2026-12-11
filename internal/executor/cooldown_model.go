package executor

// cooldownModelKey normalizes a model ID for cooldown bookkeeping. It differs
// from routeModel in one deliberate way: the literal "auto" is kept. Provider
// catalogs really advertise an "auto" model, so a failure on it must cool that
// model only instead of parking the whole account. Empty still means
// account-wide.
func cooldownModelKey(model string) string {
	return NormalizeModelName(model)
}
