package transcription

import "github.com/opengits/worker-sidecar/internal/platform/contracts"

// Canonical Document.status constants sourced from config/contracts.json.

const (
	DocStatusUnprocessed = contracts.DocumentStatusUnprocessed
	DocStatusProcessing  = contracts.DocumentStatusProcessing
	DocStatusProcessed   = contracts.DocumentStatusProcessed
	DocStatusError       = contracts.DocumentStatusError
)
