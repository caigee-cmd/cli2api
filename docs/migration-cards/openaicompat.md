# Migration card: openaicompat

- [x] Spec YAML (`internal/adapters/openaicompat/spec.yaml`)
- [x] Hooks shell (`hooks.go`)
- [x] Production prepare seam (MaybePrepareJSON / ApplyOutbound* ↔ CLI2API_ENGINE + PCT)
- [ ] Move transforms into core/policy with Class
- [ ] Corpus replay
- [ ] Shadow >=24h
- [x] Conformance C1–C8 (fixture / live:false)
- [ ] Gray 1→10→50→100
- [ ] Observe 48h + diff notes

Status: prepare seam live; gray/observe still ops (wave migrate). Live:false until account matrix available (R4).
