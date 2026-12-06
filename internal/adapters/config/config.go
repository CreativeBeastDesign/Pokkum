// Package config loads, parses, saves, and resolves Pokkum configuration
// from .pokkum.yaml, environment variables, and defaults, implementing the
// required precedence: explicit CLI flag > environment variable > profile override > project config > default.
//
// There is no generic dotted-key -> POKKUM_* environment binding here: each
// field that has an environment override reads it explicitly via os.Getenv
// at its own call site (see cmd/pokkum/build.go). Only a fixed, documented
// subset of fields has an override at all (docker.repo, docker.tags,
// security.fail_on_cve, cache.verify_mode, cache.pubkey,
// cache.keyless_identity, cache.keyless_issuer, plus the per-profile
// sourcemap setting) — see Vocabulary.md for the authoritative list.
// Everything else is config-file or flag only.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/CreativeBeastDesign/pokkum/internal/core"
	"github.com/CreativeBeastDesign/pokkum/internal/ports"
)

// ConfigFilename is the name of the configuration file.
const ConfigFilename = ports.ConfigFilename

// Manager implements ports.ConfigManager and loads/saves Pokkum configuration.
type Manager struct {
	logger     *slog.Logger
	projectDir string
	cfgPath    string
}

// Loader is an alias to Manager for backwards compatibility.
type Loader = Manager

// New creates a new configuration manager.
// It searches for .pokkum.yaml in projectDir first, then in the current working directory.
func New(projectDir string, logger *slog.Logger) (*Manager, error) {
	searchPaths := []string{projectDir, "."}
	foundPath := ""

	for _, path := range searchPaths {
		if path == "" {
			continue
		}
		fullPath := filepath.Join(path, ConfigFilename)
		if _, err := os.Stat(fullPath); err == nil {
			foundPath = fullPath
			if logger != nil {
				logger.Debug("config file found", "path", fullPath)
			}
			break
		}
	}

	if foundPath == "" && logger != nil {
		logger.Debug("config file not found", "search_paths", searchPaths)
	}

	return &Manager{
		logger:     logger,
		projectDir: projectDir,
		cfgPath:    foundPath,
	}, nil
}

// Load reads and parses .pokkum.yaml from projectDir (or current directory).
// Returns os.ErrNotExist if no configuration file is found.
//
// Parsing rejects unknown top-level or nested keys (e.g. a typo'd
// "strategey:" instead of "strategy:") rather than silently dropping them,
// matching this repo's fail-fast-before-any-network-call convention.
func (m *Manager) Load(projectDir string) (*ports.ProjectConfig, error) {
	targetPath := m.cfgPath
	if targetPath == "" {
		if projectDir != "" {
			targetPath = filepath.Join(projectDir, ConfigFilename)
		} else {
			targetPath = ConfigFilename
		}
	}

	data, err := os.ReadFile(targetPath)
	if err != nil {
		return nil, err
	}

	var cfg ports.ProjectConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: parse %s: %w", targetPath, err)
	}

	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]ports.BuildProfile)
	}
	if cfg.Image.Labels == nil {
		cfg.Image.Labels = make(map[string]string)
	}
	if cfg.Image.Annotations == nil {
		cfg.Image.Annotations = make(map[string]string)
	}
	if cfg.Image.Env == nil {
		cfg.Image.Env = make(map[string]string)
	}

	return &cfg, nil
}

// Save marshals and writes a ProjectConfig to .pokkum.yaml in projectDir.
func (m *Manager) Save(projectDir string, cfg *ports.ProjectConfig) error {
	if cfg == nil {
		return fmt.Errorf("config: project config is nil")
	}

	if cfg.Version == 0 {
		cfg.Version = ports.ConfigSchemaVersion
	}

	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("config: marshal %s: %w", ConfigFilename, err)
	}

	outPath := filepath.Join(projectDir, ConfigFilename)
	if err := os.WriteFile(outPath, data, 0644); err != nil {
		return fmt.Errorf("config: write %s: %w", outPath, err)
	}

	return nil
}

// ApplyProfile applies a named profile onto a base ProjectConfig and returns a merged copy.
func (m *Manager) ApplyProfile(base *ports.ProjectConfig, profileName string) (*ports.ProjectConfig, error) {
	if base == nil {
		return nil, fmt.Errorf("config: base config is nil")
	}

	profileName = strings.TrimSpace(profileName)
	if profileName == "" {
		return base, nil
	}

	profile, ok := base.Profiles[profileName]
	if !ok {
		return nil, fmt.Errorf("profile %q not found in configuration", profileName)
	}

	// Deep copy base config
	merged := deepCopyProjectConfig(base)

	if profile.Base != "" {
		merged.Base = profile.Base
	}
	if profile.Strategy != "" {
		merged.Strategy = profile.Strategy
	}
	if profile.Runtime != "" {
		merged.Runtime = profile.Runtime
	}
	if profile.StubLauncher != nil {
		val := *profile.StubLauncher
		merged.StubLauncher = &val
	}
	if len(profile.Platforms) > 0 {
		merged.Platforms = append([]string{}, profile.Platforms...)
	}
	if len(profile.Build.ExcludeRoutes) > 0 {
		merged.Build.ExcludeRoutes = append([]string{}, profile.Build.ExcludeRoutes...)
	}
	if profile.Docker.Repo != "" {
		merged.Docker.Repo = profile.Docker.Repo
	}
	if len(profile.Docker.Tags) > 0 {
		merged.Docker.Tags = append([]string{}, profile.Docker.Tags...)
	}

	// Image overrides
	if profile.Image.Port != 0 {
		merged.Image.Port = profile.Image.Port
	}
	if profile.Image.ProbePort != 0 {
		merged.Image.ProbePort = profile.Image.ProbePort
	}
	if profile.Image.User != "" {
		merged.Image.User = profile.Image.User
	}
	if profile.Image.WorkingDir != "" {
		merged.Image.WorkingDir = profile.Image.WorkingDir
	}
	if profile.Image.ShutdownTimeout != "" {
		merged.Image.ShutdownTimeout = profile.Image.ShutdownTimeout
	}
	if profile.Image.Origin != "" {
		merged.Image.Origin = profile.Image.Origin
	}
	if profile.Image.ProtocolHeader != "" {
		merged.Image.ProtocolHeader = profile.Image.ProtocolHeader
	}
	if profile.Image.HostHeader != "" {
		merged.Image.HostHeader = profile.Image.HostHeader
	}
	if profile.Image.AddressHeader != "" {
		merged.Image.AddressHeader = profile.Image.AddressHeader
	}
	if profile.Image.XFFDepth != 0 {
		merged.Image.XFFDepth = profile.Image.XFFDepth
	}
	if profile.Image.BodySizeLimit != "" {
		merged.Image.BodySizeLimit = profile.Image.BodySizeLimit
	}
	if profile.Image.ReadyPath != "" {
		merged.Image.ReadyPath = profile.Image.ReadyPath
	}
	if len(profile.Image.Ports) > 0 {
		merged.Image.Ports = append([]int{}, profile.Image.Ports...)
	}
	if len(profile.Image.RequireEnv) > 0 {
		merged.Image.RequireEnv = append([]string{}, profile.Image.RequireEnv...)
	}
	for k, v := range profile.Image.Labels {
		if merged.Image.Labels == nil {
			merged.Image.Labels = make(map[string]string)
		}
		merged.Image.Labels[k] = v
	}
	for k, v := range profile.Image.Annotations {
		if merged.Image.Annotations == nil {
			merged.Image.Annotations = make(map[string]string)
		}
		merged.Image.Annotations[k] = v
	}
	for k, v := range profile.Image.Env {
		if merged.Image.Env == nil {
			merged.Image.Env = make(map[string]string)
		}
		merged.Image.Env[k] = v
	}

	// Security overrides
	if profile.Security.FailOnCVE != "" {
		merged.Security.FailOnCVE = profile.Security.FailOnCVE
	}
	if profile.Security.VerifyBase != nil {
		val := *profile.Security.VerifyBase
		merged.Security.VerifyBase = &val
	}
	if profile.Build.AllowServerCodeInStatic != nil {
		val := *profile.Build.AllowServerCodeInStatic
		merged.Build.AllowServerCodeInStatic = &val
	}
	if profile.Security.AllowIncompleteScans != nil {
		val := *profile.Security.AllowIncompleteScans
		merged.Security.AllowIncompleteScans = &val
	}
	if profile.Security.FailOnUnfixed != nil {
		val := *profile.Security.FailOnUnfixed
		merged.Security.FailOnUnfixed = &val
	}
	if len(profile.Security.AllowSecretPatterns) > 0 {
		merged.Security.AllowSecretPatterns = append([]string{}, profile.Security.AllowSecretPatterns...)
	}
	if len(profile.Security.VEXExemptions) > 0 {
		merged.Security.VEXExemptions = append([]ports.VEXExemptionConfig{}, profile.Security.VEXExemptions...)
	}

	// SBOM overrides
	if profile.SBOM.Format != "" {
		merged.SBOM.Format = profile.SBOM.Format
	}
	if profile.SBOM.Attach != "" {
		merged.SBOM.Attach = profile.SBOM.Attach
	}

	// Cache overrides
	if profile.Cache.Enabled != nil {
		val := *profile.Cache.Enabled
		merged.Cache.Enabled = &val
	}
	if profile.Cache.VerifyMode != "" {
		merged.Cache.VerifyMode = profile.Cache.VerifyMode
	}
	if profile.Cache.Pubkey != "" {
		merged.Cache.Pubkey = profile.Cache.Pubkey
	}
	if profile.Cache.KeylessIdentity != "" {
		merged.Cache.KeylessIdentity = profile.Cache.KeylessIdentity
	}
	if profile.Cache.KeylessIssuer != "" {
		merged.Cache.KeylessIssuer = profile.Cache.KeylessIssuer
	}

	// OTel overrides
	if profile.OTel.Sidecar != nil {
		val := *profile.OTel.Sidecar
		merged.OTel.Sidecar = &val
	}
	if profile.OTel.Tracing != nil {
		val := *profile.OTel.Tracing
		merged.OTel.Tracing = &val
	}
	if profile.OTel.Metrics != nil {
		val := *profile.OTel.Metrics
		merged.OTel.Metrics = &val
	}

	merged.Deploy = MergeDeployConfig(merged.Deploy, profile.Deploy)

	return merged, nil
}

// GenerateDefault creates a new ProjectConfig template based on InitConfigOptions.
func (m *Manager) GenerateDefault(opts ports.InitConfigOptions) *ports.ProjectConfig {
	basePreset := opts.BasePreset
	if basePreset == "" {
		basePreset = "distroless"
	}
	strategy := opts.Strategy
	if strategy == "" {
		strategy = "layered"
	}

	// Cross-field composition, not three independent defaults.
	//
	// core rejects runtime=node on any strategy but layered, and on any base
	// that ships no Node binary — the runtime IS base-image content for node.
	// Each of the three values is individually valid in every combination, so
	// `pokkum config validate` (which checks fields, not their composition)
	// would pass a config `pokkum build` then refuses. That is exactly the
	// shape of the 2026-08-19 init bug, one field wider, and the only place
	// that can prevent it is here — the generator that picks all three.
	runtime := opts.Runtime
	if runtime == string(ports.RuntimeNode) {
		if strategy != string(ports.StrategyLayered) {
			// The caller asked for a combination that cannot build. Drop back
			// to the runtime that supports every strategy rather than
			// overriding the strategy the user explicitly picked.
			//
			// Deliberately a NEGATIVE check (!= layered) rather than an
			// enumeration of exe and static. A strategy added later is caught
			// by it automatically, and errs toward the runtime that works
			// everywhere — conservative if that strategy turns out to support
			// node, never invalid. The positive form would silently emit
			// `runtime: node` for it (`mem:self_review_checklist` row 11).
			runtime = ""
		} else if basePreset != string(ports.BaseImageDistrolessNode) && basePreset != string(ports.BaseImageCustom) {
			basePreset = string(ports.BaseImageDistrolessNode)
		}
	}

	// The default base is written as no base at all. An explicit
	// `base: distroless` is an instruction — it pins cc-debian12 — while an
	// absent one lets each build pick the right default: the lean
	// distroless-nossl when nothing shipped needs more than glibc, and
	// chainguard/static for `strategy: static`. Writing the default out
	// (as init did until 2026-12-05) silently opted every generated project
	// out of both, and put static projects on cc-debian12.
	writtenBase := basePreset
	if writtenBase == string(ports.BaseImageDistroless) {
		writtenBase = ""
	}

	cfg := &ports.ProjectConfig{
		Version: ports.ConfigSchemaVersion,
		Docker: ports.DockerConfig{
			Repo: opts.Repo,
		},
		Strategy:  strategy,
		Runtime:   runtime,
		Base:      writtenBase,
		Platforms: []string{"linux/amd64", "linux/arm64"},
		Security: ports.SecurityConfig{
			FailOnCVE: opts.FailOnCVE,
		},
		SBOM: ports.SBOMConfig{
			// Both written from the port's own constants rather than as string
			// literals. "attestation" used to sit in Attach — a plausible word,
			// since an SBOM really is attached as an attestation, but never one
			// of the mode's values — so every `pokkum init` produced a config
			// that `pokkum build` refused to start with. Referencing the
			// constants makes that class of typo a compile error.
			Format: string(ports.SBOMFormatSPDXJSON),
			Attach: string(ports.DefaultSBOMAttachMode),
		},
		Profiles: make(map[string]ports.BuildProfile),
	}

	if opts.EnableLocalProfile {
		f := false
		cfg.Profiles["local"] = ports.BuildProfile{
			Output:    "local",
			Platforms: []string{"local"},
			Sourcemap: boolPtr(true),
			Security: ports.SecurityConfig{
				VerifyBase: &f,
			},
			SBOM: ports.SBOMConfig{
				Format: string(ports.SBOMFormatNone),
			},
		}
	}

	return cfg
}

func boolPtr(b bool) *bool {
	return &b
}

// MergeDeployConfig applies a profile's deploy block over a base one and
// returns the result.
//
// It is exported and called by ApplyProfile rather than inlined into it
// because `pokkum config validate` needs the SAME merge: a deploy block's
// validity is cross-field — the target decides whether the method,
// application and update_image settings are legal — and those fields inherit
// from the base config. Validating a profile's raw block in isolation
// therefore accepts configurations the deploy path then refuses (a base with
// `update_image: true` for Dokploy, plus a profile that switches the target to
// SwiftWave, which cannot honour it). Two implementations of this merge would
// drift, and the drift would land exactly in the gap between what validation
// accepts and what deploy does — so there is one.
//
// Like the rest of ApplyProfile this is hand-written per field: a new
// DeployConfig field needs a line here, or `--profile <name>` parses it,
// validates it, and then discards it (self-review checklist row 10).
// cmd/pokkum/deploy_config_test.go walks the struct by reflection and fails
// naming any field this function forgets.
func MergeDeployConfig(base, profile ports.DeployConfig) ports.DeployConfig {
	merged := base

	if profile.Target != "" {
		merged.Target = profile.Target
	}
	if profile.Method != "" {
		merged.Method = profile.Method
	}
	if profile.Endpoint != "" {
		merged.Endpoint = profile.Endpoint
	}
	if profile.EndpointEnv != "" {
		merged.EndpointEnv = profile.EndpointEnv
	}
	if profile.Application != "" {
		merged.Application = profile.Application
	}
	if profile.TokenEnv != "" {
		merged.TokenEnv = profile.TokenEnv
	}
	if profile.Auto != nil {
		val := *profile.Auto
		merged.Auto = &val
	}
	if profile.UpdateImage != nil {
		val := *profile.UpdateImage
		merged.UpdateImage = &val
	}
	if profile.RegistryURL != "" {
		merged.RegistryURL = profile.RegistryURL
	}
	if profile.RegistryUsernameEnv != "" {
		merged.RegistryUsernameEnv = profile.RegistryUsernameEnv
	}
	if profile.RegistryPasswordEnv != "" {
		merged.RegistryPasswordEnv = profile.RegistryPasswordEnv
	}
	if profile.Timeout != "" {
		merged.Timeout = profile.Timeout
	}

	return merged
}

func deepCopyProjectConfig(src *ports.ProjectConfig) *ports.ProjectConfig {
	if src == nil {
		return nil
	}
	dst := *src

	if src.StubLauncher != nil {
		v := *src.StubLauncher
		dst.StubLauncher = &v
	}

	if len(src.Platforms) > 0 {
		dst.Platforms = append([]string{}, src.Platforms...)
	}
	if len(src.Docker.Tags) > 0 {
		dst.Docker.Tags = append([]string{}, src.Docker.Tags...)
	}
	if len(src.Build.ExcludeRoutes) > 0 {
		dst.Build.ExcludeRoutes = append([]string{}, src.Build.ExcludeRoutes...)
	}

	// Clone maps
	if src.Image.Labels != nil {
		dst.Image.Labels = make(map[string]string, len(src.Image.Labels))
		for k, v := range src.Image.Labels {
			dst.Image.Labels[k] = v
		}
	}
	if src.Image.Annotations != nil {
		dst.Image.Annotations = make(map[string]string, len(src.Image.Annotations))
		for k, v := range src.Image.Annotations {
			dst.Image.Annotations[k] = v
		}
	}
	if src.Image.Env != nil {
		dst.Image.Env = make(map[string]string, len(src.Image.Env))
		for k, v := range src.Image.Env {
			dst.Image.Env[k] = v
		}
	}
	if len(src.Image.Ports) > 0 {
		dst.Image.Ports = append([]int{}, src.Image.Ports...)
	}
	if len(src.Image.RequireEnv) > 0 {
		dst.Image.RequireEnv = append([]string{}, src.Image.RequireEnv...)
	}

	if src.Security.VerifyBase != nil {
		v := *src.Security.VerifyBase
		dst.Security.VerifyBase = &v
	}
	if src.Build.AllowServerCodeInStatic != nil {
		v := *src.Build.AllowServerCodeInStatic
		dst.Build.AllowServerCodeInStatic = &v
	}
	if src.Security.AllowIncompleteScans != nil {
		v := *src.Security.AllowIncompleteScans
		dst.Security.AllowIncompleteScans = &v
	}
	if src.Security.FailOnUnfixed != nil {
		v := *src.Security.FailOnUnfixed
		dst.Security.FailOnUnfixed = &v
	}
	if len(src.Security.AllowSecretPatterns) > 0 {
		dst.Security.AllowSecretPatterns = append([]string{}, src.Security.AllowSecretPatterns...)
	}
	if len(src.Security.VEXExemptions) > 0 {
		dst.Security.VEXExemptions = append([]ports.VEXExemptionConfig{}, src.Security.VEXExemptions...)
	}

	if src.Cache.Enabled != nil {
		v := *src.Cache.Enabled
		dst.Cache.Enabled = &v
	}

	if src.OTel.Sidecar != nil {
		v := *src.OTel.Sidecar
		dst.OTel.Sidecar = &v
	}
	if src.OTel.Tracing != nil {
		v := *src.OTel.Tracing
		dst.OTel.Tracing = &v
	}
	if src.OTel.Metrics != nil {
		v := *src.OTel.Metrics
		dst.OTel.Metrics = &v
	}

	if src.Deploy.Auto != nil {
		v := *src.Deploy.Auto
		dst.Deploy.Auto = &v
	}
	if src.Deploy.UpdateImage != nil {
		v := *src.Deploy.UpdateImage
		dst.Deploy.UpdateImage = &v
	}

	if src.Profiles != nil {
		dst.Profiles = make(map[string]ports.BuildProfile, len(src.Profiles))
		for k, v := range src.Profiles {
			dst.Profiles[k] = v
		}
	}

	return &dst
}

// ResolveBuildTimestamp resolves the SOURCE_DATE_EPOCH for reproducible builds.
func (m *Manager) ResolveBuildTimestamp() (time.Time, error) {
	if val := os.Getenv("SOURCE_DATE_EPOCH"); val != "" {
		t, err := core.ParseSourceDateEpoch(val)
		if err != nil {
			return time.Time{}, err
		}
		if m.logger != nil {
			m.logger.Debug("source date epoch from environment variable", "timestamp", t.Unix())
		}
		return t, nil
	}

	cmd := "git"
	args := []string{"log", "-1", "--pretty=%ct"}
	out, err := runCommand(cmd, args)
	if err == nil && strings.TrimSpace(out) != "" {
		parsed, err := core.ParseSourceDateEpoch(strings.TrimSpace(out))
		if err == nil {
			if m.logger != nil {
				m.logger.Debug("source date epoch from git commit time", "timestamp", parsed.Unix())
			}
			return parsed, nil
		}
	}

	if m.logger != nil {
		m.logger.Debug("could not determine source date epoch from git, using epoch")
	}
	return time.Time{}, nil
}

func runCommand(cmd string, args []string) (string, error) {
	out, err := exec.Command(cmd, args...).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
