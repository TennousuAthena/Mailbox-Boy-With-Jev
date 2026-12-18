package schemas

import "embed"

//go:embed mailbox-labeler-state.v1.json systemone-request.v1.json systemone-response.v1.json examples/*.json
var FS embed.FS
