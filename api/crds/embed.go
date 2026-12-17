package crds

import "embed"

// FS embeds the generated Seaplane CRD manifests used for shared validation.
//
//go:embed *.yaml
var FS embed.FS
