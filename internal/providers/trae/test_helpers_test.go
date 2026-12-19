package trae

// parseEntitlementUsage sums every credit pack (both buckets) across the live
// parseEntitlementBuckets split. Kept in tests as a readability helper.
func parseEntitlementUsage(body []byte) (remain, used, total int64) {
	general, work := parseEntitlementBuckets(body)
	return general.remain + work.remain, general.used + work.used, general.total + work.total
}
