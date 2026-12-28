# Migration card: opencode

- [x] Spec YAML (`internal/adapters/opencode/spec.yaml`)
- [x] Hooks (`internal/adapters/opencode/hooks.go`)
- [x] Production prepare seam — exclusive Spec+Hooks (always ModeV2): typed `buildChatBody` + raw via `MaybePrepareJSON`
- [x] Transforms registered in `internal/core/policy` with Protocol/Compat class (3 transforms)
- [x] Conformance C1–C8 (fixture; live:false until account matrix available, R4)
- [x] Gray / observe retired — `CLI2API_ENGINE` is a ModeV2 no-op (no DiffBodies)

Status: exclusive Spec+Hooks prepare live on the chat path (ModeV2); `CLI2API_ENGINE` accepted as a no-op.