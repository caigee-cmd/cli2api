# Migration card: workbuddy

- [x] Spec YAML (`internal/adapters/workbuddy/spec.yaml`)
- [x] Hooks (`internal/adapters/workbuddy/hooks.go`)
- [x] Production prepare seam — exclusive Spec+Hooks (always ModeV2): `prepareBodyObj` (typed + raw) via `ApplyOutboundMap`
- [x] Transforms registered in `internal/core/policy` with Protocol/Compat class (11 transforms)
- [x] Conformance C1–C8 (fixture; live:false until account matrix available, R4)
- [x] Gray / observe retired — `CLI2API_ENGINE` is a ModeV2 no-op (no DiffBodies)

Status: exclusive Spec+Hooks prepare live on the chat path (ModeV2); `CLI2API_ENGINE` accepted as a no-op.