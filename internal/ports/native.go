package ports

import "context"

// NativeInspectionResult reports what a NativeInspector found when inspecting
// a project directory for native Node C++ addons and computed dynamic import() calls.
type NativeInspectionResult struct {
	// HasNativeModules is true if any native module, .node binary, or native package
	// dependency was detected.
	HasNativeModules bool

	// HasUnsupportedDynamicImports is true if any computed/dynamic import() call was found.
	HasUnsupportedDynamicImports bool

	// DetectedModules contains the names of detected native packages or relative paths of .node binaries.
	DetectedModules []string

	// DetectedDynamicImports contains file:line locations of untraceable dynamic imports.
	DetectedDynamicImports []string

	// RequiredSOLibs lists shared library .so filenames required by target ELF binaries
	// beyond what the base image surface provides.
	RequiredSOLibs []string

	// GlibcVersionMax is the highest GLIBC_X.YY symbol version detected across target ELF binaries.
	GlibcVersionMax string

	// Reasons provides human-readable explanations for all detected items.
	Reasons []string
}

// NativeInspector verifies whether a project can be safely compiled into a
// single-executable container image without native addon or dynamic import failures.
type NativeInspector interface {
	Inspect(ctx context.Context, projectDir string, targetPlatform Platform) (NativeInspectionResult, error)
}

// SharedLibraryChecker reports which ELF files under a set of roots need a
// shared library a base image does not provide. It backs the lean-base
// selection (BaseImageDistrolessNoSSL): core asks it before resolving the base
// whether the project's node_modules needs anything beyond glibc, and again
// after Prepare about the trees and the Bun binary that actually ship.
type SharedLibraryChecker interface {
	// UnsatisfiedLibraries walks every root (a directory, or a single file),
	// and returns one human-readable finding per ELF that needs a DT_NEEDED
	// soname outside provided, or that looks like an ELF but cannot be parsed
	// (an unreadable ELF is a finding, never a pass). A root that does not
	// exist is skipped; whether that is acceptable is the caller's decision.
	// Findings are sorted.
	UnsatisfiedLibraries(ctx context.Context, roots []string, provided map[string]bool) ([]string, error)

	// ForeignNativeBinaries returns, sorted, every native binary under roots
	// built for another OS (Mach-O, or a PE .node/.dll/.exe). Its presence in
	// a HOST tree means the Linux build will install a counterpart this host
	// does not have (macOS's @img/sharp-darwin-arm64 implies
	// @img/sharp-linux-x64, which needs libstdc++), so nothing about the Linux
	// counterpart's needs can be proven from the host. Packages that exist only
	// for another OS and have no Linux counterpart (fsevents) are not reported.
	ForeignNativeBinaries(ctx context.Context, roots []string) ([]string, error)
}
