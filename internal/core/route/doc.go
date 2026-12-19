// Package route will own Pool selection, cooldown, session affinity, and
// error classification (moved from the legacy executor package during W9–W10).
//
// Current status:
//   - Select / SelectStateful cover prefer-pin, priority, least_busy, fill_first,
//     round_robin, smooth WRR, FEFO, adaptive (AdaptivePickWeighted + roll), and
//     aggregation priority tiers (top AggPriority then adaptive) over Candidate
//     snapshots (no Pool lock, no SQLite).
//   - Production PickRoute still lives in internal/executor for filtering;
//     mapped strategies always finish via SelectStateful (exclusive; no
//     DiffBodies / [route-shadow] dual observe).
//   - Region latch (largest / sticky / stale drop) lives in SelectStateful via
//     State.LatchRegion.
//   - Cross-seat aggregation ordering uses OrderSeats / WalkSeats; CompilePipeline
//     lives here for aggregation documents.
package route
