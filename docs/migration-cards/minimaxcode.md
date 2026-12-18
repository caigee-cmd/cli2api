# Migration card: minimaxcode

- [x] Spec YAML (`internal/adapters/minimaxcode/spec.yaml`)
- [x] Hooks (`internal/adapters/minimaxcode/hooks.go`)
- [x] Identity contract — `Identity()` declares `typed_builder` (`providers/minimaxcode.buildChatBody`); `TransformIDs()` empty, `PrepareBody` byte-identical
- [x] Conformance C1–C8 (fixture; live:false until account matrix available, R4)
- [x] Gray / observe retired — `CLI2API_ENGINE` is a ModeV2 no-op (no DiffBodies)

Status: identity Spec+Hooks adapter (ModeV2); outbound body is rebuilt by the typed builder, not a `[]byte` transform.