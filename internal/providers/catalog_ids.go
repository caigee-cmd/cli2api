package providers

// FreeCatalogIDs returns every id spelling (public, native, display) of the
// models a provider prices at zero. A free model spends no credits, so the
// routing pool has to know about it to keep serving it from an account whose
// paid quota is exhausted.
func FreeCatalogIDs(models []ModelInfo) []string {
	var ids []string
	for _, model := range models {
		if !model.Free {
			continue
		}
		ids = append(ids, model.PublicModel, model.NativeModel, model.DisplayName)
	}
	return ids
}
