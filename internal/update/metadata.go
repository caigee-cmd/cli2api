package update

import "context"

// JobMetadata is collected by the host executor at the exact point each
// artifact is verified. The service persists every update before proceeding so
// a crash cannot lose the digest, backup hash, or service instance identity.
// CredentialEnvelopeV2 is the store's minimum compatible credential envelope
// marker, resolved from the database when the host updater checks rollback
// compatibility.
const CredentialEnvelopeV2 = "secret-envelope-v2"

type JobMetadata struct {
	ArtifactDigest                 string
	BackupHash                     string
	ServiceInstanceID              string
	PreviousVersion                string
	PreviousImageID                string
	RollbackImage                  string
	TargetImage                    string
	HostBinaryDigest               string
	PreviousHostBinaryDigest       string
	DataMountIdentity              string
	PreviousNetworks               map[string][]string
	MinimumCompatibleVersion       string
	TargetMinimumCompatibleVersion string
}

type jobMetadataReporterKey struct{}

// WithJobMetadataReporter installs a callback used by the executor to report
// verified metadata without changing the long-standing applier signature.
func WithJobMetadataReporter(ctx context.Context, reporter func(JobMetadata)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if reporter == nil {
		return ctx
	}
	return context.WithValue(ctx, jobMetadataReporterKey{}, reporter)
}

// ReportJobMetadata reports verified metadata to the service, if present.
func ReportJobMetadata(ctx context.Context, metadata JobMetadata) {
	if ctx == nil {
		return
	}
	reporter, _ := ctx.Value(jobMetadataReporterKey{}).(func(JobMetadata))
	if reporter != nil {
		reporter(metadata)
	}
}
