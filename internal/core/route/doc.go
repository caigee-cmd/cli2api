// Package route will own Pool selection, cooldown, session affinity, and
// error classification (moved from the legacy executor package during W9–W10).
// Gate0/W1 keep this package as the future home; behavior still lives in the
// legacy executor until cutover.
package route
