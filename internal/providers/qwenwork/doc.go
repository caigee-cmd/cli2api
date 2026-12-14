// Package qwenwork implements the QwenWork in-process provider.
//
// Wire-protocol facts (device-authorization endpoints, COSY header set,
// wrapped SSE frame shape, error-frame precedence) were cross-checked against
// nostalgia296/qwenwork2api-makers
// (https://github.com/nostalgia296/qwenwork2api-makers), a JavaScript project
// that declares no license. No code is imported or copied; this package is an
// independent Go implementation on cli2api's Provider Adapter surface, reusing
// the COSY signing approach of internal/providers/qoder. The camelCase import
// shape accepts that project's account export.
//
// Daily free credits: the current desktop bundles (both editions 2.1.0) call
// GET /sash/api/v1/me/daily-check-in/status and POST .../claim, gated by the
// remote `operations/announcement:credits-growth-card` config. Both production
// gateways answer 404 for that prefix, so check-in reports the grant as
// unconfirmed. Spendable credits come from GET /api/v1/adapter/user/balance
// and the active rows of GET /api/v1/adapter/user/wallets. A row expiring at
// the next 00:00 Asia/Shanghai is the daily grant; other rows are longer packs.
// account-context quota.remaining is not the balance the desktop shows.
package qwenwork
