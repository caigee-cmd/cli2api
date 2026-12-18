# Migration card: trae

- [x] Spec YAML (`internal/adapters/trae/spec.yaml`)
- [x] Hooks shell (`hooks.go`)
- [x] Transforms in core/policy with Class (incl. sanitize + PrimaryScene-aware set_function)
- [x] Production prepare seam (`prepareBodyObj` ↔ `CLI2API_ENGINE`; scene from `sceneFor`)
- [ ] Corpus replay
- [ ] Shadow >=24h
- [x] Conformance C1–C8 (fixture / live:false)
- [ ] Gray 1→10→50→100
- [ ] Observe 48h + diff notes

Status: dual-stack live on chat prepare; default remains legacy. Live:false conformance until account matrix available (R4).
