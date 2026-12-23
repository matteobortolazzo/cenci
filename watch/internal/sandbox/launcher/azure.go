package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// azureCredsStageDir is where the host's Azure CLI auth files are staged
// read-only inside the container. entrypoint.sh's seed_azure_creds
// (sandbox/lib/seed-auth.sh) reads exactly this directory and seeds the set
// once into /home/dev/.azure — the two paths are a contract; changing one
// without the other silently stops Azure auth from reaching the sandbox.
const azureCredsStageDir = "/tmp/host-azure-creds"

// azureSeededMarkerPath is the marker seed_azure_creds (sandbox/lib/seed-auth.sh,
// AZURE_SEEDED_MARKER_NAME, with the content AZURE_SEEDED_MARKER_TOKEN) writes
// into the home volume after it seeded the host's Azure copies. warnAzureKeptCopies probes its presence on every launch
// whose decision is not staged, so a withdrawn grant that kept those copies is
// not silent. Like azureCredsStageDir the path is a contract with seed-auth.sh:
// changing one side without the other silently stops the warning. The marker is
// container-controlled (the `dev` user can replace it with a symlink to a device
// or a FIFO), so it is only ever probed with a bounded `test -f` and its content
// is never read or printed.
const azureSeededMarkerPath = "/home/dev/.azure/.cenci-host-seeded"

// azureCredFiles are the files under the host's ~/.azure that carry auth
// state, and the ONLY ones ever staged into a container. Kept byte-identical
// to AZURE_CRED_FILES in sandbox/lib/seed-auth.sh, which consumes them on the
// other side of the boundary:
//
//   - azureProfile.json — the signed-in identity and its subscriptions
//   - msal_token_cache.json — that identity's access/refresh tokens
//   - service_principal_entries.json — service-principal secrets
//
// The rest of ~/.azure (telemetry, command caches, logs, `az config`
// defaults) is deliberately left on the host: it is not auth, it can run to
// hundreds of megabytes, and the container has no reason to see it.
var azureCredFiles = []string{
	"azureProfile.json",
	"msal_token_cache.json",
	"service_principal_entries.json",
}

// The closed set of reasons an AzureDecision carries. The decision evaluates
// them in this order: not-requested, denied, no-grant, then the image's
// capability.
const (
	azureReasonStaged       = "staged"
	azureReasonNotRequested = "not-requested"
	azureReasonDenied       = "denied"
	azureReasonNoGrant      = "no-grant"
	azureReasonUnsupported  = "capability-unsupported"
	azureReasonUnverifiable = "capability-unverifiable"
	azureReasonStale        = "capability-stale"
)

// The one-line remedies, one per blocked reason. They name a host config key or
// a command and never carry credential contents, a path or a subscription.
const (
	azureRemedyNotRequested = `set "sandbox": {"azure": true} in the repository's .cenci/config.json to request the Azure CLI`
	azureRemedyDenied       = "remove this repository's root from sandboxAzure.deniedRepositories in the host config to allow staging"
	azureRemedyNoGrant      = "add this repository's root to sandboxAzure.repositories in the host config to allow staging the host's Azure credentials"
	azureRemedyUnsupported  = "the selected image has no Azure CLI; run /cenci:configure to add the azure fragment to .cenci/Dockerfile, then 'cenci sandbox build'"
	azureRemedyUnverifiable = "the selected image's Azure CLI could not be verified; run 'cenci sandbox build' (a custom .cenci/Dockerfile needs the managed azure block from /cenci:configure)"
	azureRemedyStale        = "the selected image was built against an older sandbox base; run 'cenci sandbox build'"
)

// The container label that records whether a container was created with the
// Azure staging mounts, and its two values. Mounts are fixed for a container's
// lifetime, so reuse compares this against the current decision.
const (
	azureStagingLabel  = "cenci-sand.azure-staging"
	azureStagingStaged = "staged"
	azureStagingNone   = "none"
)

// AzureDecision is the single launcher decision about staging the host's Azure
// credentials: whether they are staged, the closed-set reason, and a one-line
// remedy that never carries sensitive data (#1803). It is the only input to
// audit, create, reuse, reseed and the `cenci open` note, and its zero value is
// not staged.
type AzureDecision struct {
	Staged bool
	Reason string
	Remedy string
}

// azureRemedies maps each blocked reason to its remedy.
var azureRemedies = map[string]string{
	azureReasonNotRequested: azureRemedyNotRequested,
	azureReasonDenied:       azureRemedyDenied,
	azureReasonNoGrant:      azureRemedyNoGrant,
	azureReasonUnsupported:  azureRemedyUnsupported,
	azureReasonUnverifiable: azureRemedyUnverifiable,
	azureReasonStale:        azureRemedyStale,
}

// azureBlocked builds the not-staged decision for reason.
func azureBlocked(reason string) AzureDecision {
	return AzureDecision{Reason: reason, Remedy: azureRemedies[reason]}
}

// posture is the audit view of the decision.
func (d AzureDecision) posture() AzureCredentialsPosture {
	return AzureCredentialsPosture(d)
}

// azureStagingValue is the cenci-sand.azure-staging value of a container created
// with (staged) or without the Azure staging mounts.
func azureStagingValue(staged bool) string {
	if staged {
		return azureStagingStaged
	}
	return azureStagingNone
}

// RepoAzureConfig reads <repoRoot>/.cenci/config.json's "sandbox.azure" key —
// the tool request that makes /cenci:configure bake
// sandbox/fragments/azure.dockerfile into the repo image. It is a request only:
// staging the host's credentials also needs the host grant and an image that
// provides the CLI (see AzureDecision). Failure classification is
// repoSandboxBoolConfig's: absent file/key and an explicit false are off,
// anything malformed is a hard error rather than a silent off.
func RepoAzureConfig(repoRoot string) (bool, error) {
	return repoSandboxBoolConfig(repoRoot, "azure")
}

// azurePolicy is what the config files say about staging Azure credentials for
// one launch: the repository's tool request, and the host-only grant and denial
// of its root. Granted and Denied are only ever read for a requesting repository.
type azurePolicy struct {
	Requested bool
	Granted   bool
	Denied    bool
}

// readAzurePolicy reads the repository's `sandbox.azure` request and, only for a
// repository that requested it, the host-only `sandboxAzure.repositories` grant
// and `sandboxAzure.deniedRepositories` denial. Outside repo scope there is no
// request and nothing is read (`sandbox.azure` lives in a repo's own config).
// The host config is the fleet config (run.DefaultConfigPath); a repository's
// own `sandboxAzure` key is never consulted, so a repository cannot grant itself
// access.
//
// Everything malformed is a hard error that names the host config file, never a
// silent no-grant (#632): the block must be an object with only the two known
// keys, each an array of canonical absolute repository roots. It runs before any
// runtime call. A missing config file or a missing `sandboxAzure` key is simply
// no grant.
func readAzurePolicy(scope Scope, home string) (azurePolicy, error) {
	if scope.WorkspaceScope != "repo" {
		return azurePolicy{}, nil
	}
	requested, err := RepoAzureConfig(scope.RepoRoot)
	if err != nil {
		return azurePolicy{}, err
	}
	if !requested {
		return azurePolicy{}, nil
	}
	granted, denied, err := readAzureHostLists(run.DefaultConfigPath(), scope, home)
	if err != nil {
		return azurePolicy{}, err
	}
	return azurePolicy{
		Requested: true,
		Granted:   slices.Contains(granted, scope.RepoRoot),
		Denied:    slices.Contains(denied, scope.RepoRoot),
	}, nil
}

// readAzureHostLists reads the two repository-root lists of the host config's
// `sandboxAzure` block. The file's trust checks are readHostProfile's and run
// only when the key is present: it must be a regular file under the host home,
// outside every workspace and repository, and writable by its owner alone.
func readAzureHostLists(path string, scope Scope, home string) (granted, denied []string, err error) {
	if path == "" {
		return nil, nil, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("host config %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("host config %s must be a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("host config %s: %w", path, err)
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	raw, ok := config["sandboxAzure"]
	if !ok {
		return nil, nil, nil
	}
	if err := checkHostProfilePath(path, home, scope); err != nil {
		return nil, nil, fmt.Errorf("%s: sandboxAzure: %w", path, err)
	}
	if err := validatePersonalFile(path, info); err != nil {
		return nil, nil, fmt.Errorf("%s: sandboxAzure: %w", path, err)
	}
	var block map[string]json.RawMessage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &block) != nil {
		return nil, nil, fmt.Errorf("%s: sandboxAzure must be an object", path)
	}
	var unknown []string
	for key := range block {
		if key != "repositories" && key != "deniedRepositories" {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		// %q keeps a control character in a JSON key from reaching the terminal.
		return nil, nil, fmt.Errorf("%s: sandboxAzure[%q] is not supported; only sandboxAzure.repositories and sandboxAzure.deniedRepositories exist", path, unknown[0])
	}
	granted, err = azureRootList(path, "repositories", block)
	if err != nil {
		return nil, nil, err
	}
	denied, err = azureRootList(path, "deniedRepositories", block)
	if err != nil {
		return nil, nil, err
	}
	return granted, denied, nil
}

// azureRootList decodes one list of the sandboxAzure block. An absent key is an
// empty list; a present key must be an array (null and every other type are
// errors) of canonical absolute repository roots, the rule readHostProfile
// applies to a host profile's repositories.
func azureRootList(path, key string, block map[string]json.RawMessage) ([]string, error) {
	raw, ok := block[key]
	if !ok {
		return nil, nil
	}
	var roots []string
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &roots) != nil {
		return nil, fmt.Errorf("%s: sandboxAzure.%s must be an array of repository roots", path, key)
	}
	for _, root := range roots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || !addDirPathIsPlain(root) {
			return nil, fmt.Errorf("%s: sandboxAzure.%s: invalid repository root %q; use a canonical absolute repository root", path, key, root)
		}
	}
	return roots, nil
}

// decideAzure is the one producer of the Azure staging decision. Reasons are
// evaluated in order: not-requested, denied, no-grant, then the selected image's
// capability, so the host's consent is checked before the image is inspected and
// a denial wins over a grant. Staged requires every check to pass, and every
// other outcome is a closed-set reason with a remedy.
//
// The capability is read from the selected image's build-time labels:
//   - The shared monolith image never bakes the azure fragment, so it is
//     unsupported statically, with no runtime call.
//   - An engine with no runtime cannot inspect anything and is unverifiable
//     without executing anything.
//   - An engine with no BaseTag (the audit engines) resolves it best-effort from
//     the asset directory, so audit reports what launch would stage; if that
//     fails the classifier reads a present image as unverifiable.
func (e *Engine) decideAzure(policy azurePolicy, scope Scope) AzureDecision {
	switch {
	case !policy.Requested:
		return azureBlocked(azureReasonNotRequested)
	case policy.Denied:
		return azureBlocked(azureReasonDenied)
	case !policy.Granted:
		return azureBlocked(azureReasonNoGrant)
	}
	switch e.azureImageCapability(scope) {
	case imageCapabilitySupported:
		return AzureDecision{Staged: true, Reason: azureReasonStaged}
	case imageCapabilityUnsupported:
		return azureBlocked(azureReasonUnsupported)
	case imageCapabilityStale:
		return azureBlocked(azureReasonStale)
	default:
		return azureBlocked(azureReasonUnverifiable)
	}
}

// azureImageCapability classifies the image scope selected; see decideAzure.
func (e *Engine) azureImageCapability(scope Scope) imageCapability {
	if !scope.UsingRepoImage {
		return imageCapabilityUnsupported
	}
	if e.Runtime == "" {
		return imageCapabilityUnverifiable
	}
	engine := e
	if e.BaseTag == "" {
		if assets, err := ResolveAssetDir(); err == nil {
			if tag, err := BaseTag(assets); err == nil {
				resolved := *e
				resolved.BaseTag = tag
				engine = &resolved
			}
		}
	}
	return engine.azureCLICapability(scope.Image)
}

// azureStagingLabelValue reads the cenci-sand.azure-staging label of a running
// container: the empty string for a container created before the label existed.
// The read failure is returned, never defaulted.
func (e *Engine) azureStagingLabelValue(name string) (string, error) {
	out, err := e.inspectFormat(name, `{{with index .Config.Labels "`+azureStagingLabel+`"}}{{.}}{{end}}`, "azure staging label")
	if err != nil {
		return "", err
	}
	return trimTrailingNewline(string(out)), nil
}

// containerAzureStaging is the staging a running container was created with:
// its label when it has one, else, for a container created before the label
// existed, "staged" when any mount sits under the Azure staging directory and
// "none" otherwise. ok is false for a label that is neither value, which no
// reuse may accept.
func containerAzureStaging(label string, mounts []reuseMount) (staging string, ok bool) {
	switch label {
	case azureStagingStaged, azureStagingNone:
		return label, true
	case "":
		for _, m := range mounts {
			if strings.HasPrefix(m.Destination, azureCredsStageDir+"/") {
				return azureStagingStaged, true
			}
		}
		return azureStagingNone, true
	}
	return "", false
}

// checkAzureStagingReuse refuses to reuse a running container whose Azure
// staging differs from the current decision: its mounts are fixed for its
// lifetime, so attaching would keep staging credentials the decision no longer
// allows, or silently lack ones it now stages. An unreadable or unrecognized
// label is refused too, never guessed.
func (e *Engine) checkAzureStagingReuse(ctx launchCtx, mounts []reuseMount) error {
	name := ctx.Scope.ContainerName
	label, err := e.azureStagingLabelValue(name)
	if err != nil {
		return err
	}
	have, ok := containerAzureStaging(label, mounts)
	if !ok {
		return fmt.Errorf("running container '%s' has an unrecognized %s label; run 'cenci sandbox stop %s', then relaunch", name, azureStagingLabel, name)
	}
	if want := azureStagingValue(ctx.Azure.Staged); have != want {
		return fmt.Errorf("running container '%s' was created with Azure credential staging %q but this launch decides %q (%s); run 'cenci sandbox stop %s', then relaunch", name, have, want, ctx.Azure.Reason, name)
	}
	return nil
}
