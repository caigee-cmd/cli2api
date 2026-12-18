# Migration card: custom

- [x] Spec YAML
- [x] Hooks
- [x] Conformance C1–C8 (Gate0)
- [x] Production prepare seam (`openaicompat.PrepareLive`; `CLI2API_ENGINE_CUSTOM` ↔ `ENGINE_OPENAICOMPAT`)
- [x] Gray / observe retired — `CLI2API_ENGINE` is ModeV2 no-op (no DiffBodies)

Status: Gate0 anchor — exclusive Spec+Hooks prepare via openaicompat seam.
