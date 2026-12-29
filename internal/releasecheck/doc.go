// Package releasecheck holds release rehearsal tests for Cicadel's first-party
// Go modules. Its tests publish the checkout's modules to a local Go module
// proxy and build separate consumer modules against them without replace
// directives, the way applications resolve a tagged release.
package releasecheck

// Root is the module path of the Cicadel root module.
const Root = "github.com/cicadalabsmv/cicadel"

// Extracted describes a first-party battery that lives in its own Go module
// nested in this repository at an unchanged import path.
type Extracted struct {
	// Dir is the module directory relative to the repository root. The
	// module path is Root + "/" + Dir.
	Dir string
	// Packages are the import paths the module provides, relative to its
	// module path ("" is the module path itself).
	Packages []string
	// Dependencies are third-party modules the battery needs that the root
	// module must not require.
	Dependencies []string
}

// FirstExtractedRelease is the first release whose root module no longer
// contains the extracted packages. Each extracted module must require at least
// this root version so minimal version selection never pairs it with an older
// root that still provides the same import paths (an ambiguous import).
const FirstExtractedRelease = "v0.1.0"

// ExtractedModules lists every first-party battery extracted from the root
// module. Add an entry when another battery moves into its own module.
var ExtractedModules = []Extracted{
	{
		Dir:          "contrib/docgen",
		Packages:     []string{"docx", "pdf", "xlsx"},
		Dependencies: []string{"github.com/chromedp/chromedp", "github.com/chromedp/cdproto", "github.com/xuri/excelize/v2"},
	},
	{
		Dir:          "contrib/s3",
		Packages:     []string{""},
		Dependencies: []string{"github.com/minio/minio-go/v7"},
	},
}

// ReleasedModules lists the directories of every module released together
// with the root module (which is "."), in tag order.
var ReleasedModules = []string{".", "contrib/accounts", "contrib/docgen", "contrib/formsets", "contrib/migrations", "contrib/querygen", "contrib/s3", "contrib/staticsite"}
