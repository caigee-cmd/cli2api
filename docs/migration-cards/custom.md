# Migration card: custom

- [x] Spec YAML (`internal/adapters/custom/spec.yaml`)
- [x] Hooks (`internal/adapters/custom/hooks.go`)
- [x] Identity contract — `Identity()` declares `profile_none` (ClientParams only, no wire transforms)
- [x] Production prepare seam — exclusive Spec+Hooks (always ModeV2): `openaicompat.PrepareLive` for OpenAI raw; the `openaicompat` Spec+Hooks shell is reused (no `CLI2API_ENGINE_CUSTOM` env alias)
- [x] Conformance C1–C8 (Gate0)
- [x] Gray / observe retired — `CLI2API_ENGINE` is a ModeV2 no-op (no DiffBodies)

Status: Gate0 anchor — exclusive Spec+Hooks prepare via the openaicompat seam (ModeV2).