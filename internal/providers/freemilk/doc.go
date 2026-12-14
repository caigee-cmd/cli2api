// Package freemilk is the experimental FreeMilk adapter.
//
// Chat is OpenAI-compatible streaming against https://ai.milq.ai/chat/completions.
// The account API lives on https://api.milq.ai. Login is Google's own sign-in:
// the browser returns an identity token to a loopback callback, and that token
// is exchanged at POST /auth/google. The resulting access token is refreshed
// with POST /auth/refresh.
//
// Mode headers (x-milq-mode) come from the hosted model catalog the app stores
// locally. A model without a known mode is not sent.
package freemilk
