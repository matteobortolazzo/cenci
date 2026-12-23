package setupdefaults_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// The sandbox decision table (#1808) is checked against the real launcher: each
// case builds a repository directory, asks launcher.HasRepoImage whether the file
// is there, hands that to Resolve as the Dockerfile fact and compares the image
// setup reports with launcher.SelectImage's own answer.

const (
	// managedDockerfile carries the managed-block marker setup writes.
	managedDockerfile = "# cenci:managed-begin\nFROM cenci-sandbox-base:latest\n# cenci:managed-end\n"
	// ownerDockerfile is an owner-maintained file: it has no managed-block marker.
	ownerDockerfile = "FROM debian:bookworm\nRUN make deps\n"
	repoSlug        = "my-repo"
)

// flagCases are the three states of sandbox.enabled the table is keyed on.
var flagCases = []struct {
	name string
	repo string
}{
	{"absent", `{}`},
	{"false", `{"sandbox":{"enabled":false}}`},
	{"true", `{"sandbox":{"enabled":true}}`},
}

// sandboxRepoDir writes the case's own config bytes and, when dockerfile is not
// empty, .cenci/Dockerfile into a fresh directory.
func sandboxRepoDir(t *testing.T, config, dockerfile string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".cenci"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".cenci", "config.json"), []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if dockerfile != "" {
		if err := os.WriteFile(filepath.Join(dir, ".cenci", "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
			t.Fatalf("write Dockerfile: %v", err)
		}
	}
	return dir
}

// dockerfileFact is the fact a detector would report for dir, taken from the
// launcher's own presence check.
func dockerfileFact(dir string) setupdefaults.DockerfileState {
	if launcher.HasRepoImage(dir) {
		return setupdefaults.DockerfilePresent
	}
	return setupdefaults.DockerfileMissing
}

func TestSandboxDecisionTable_FlagAndDockerfileSixCombinations(t *testing.T) {
	type want struct {
		action     setupdefaults.DockerfileAction
		image      setupdefaults.ImageChoice
		actionNote string // substring; empty means the note must be empty
		imageNote  string
	}
	cases := []struct {
		flag       string // a name from flagCases
		dockerfile string // empty means the file is missing
		want       want
	}{
		{"absent", "", want{setupdefaults.ActionNone, setupdefaults.ImageShared, "", ""}},
		{"false", "", want{setupdefaults.ActionNone, setupdefaults.ImageShared, "", ""}},
		{"true", "", want{setupdefaults.ActionGenerate, setupdefaults.ImageShared, "", "until the generated file merges"}},
		{"absent", managedDockerfile, want{setupdefaults.ActionKeep, setupdefaults.ImageRepo, "", ""}},
		{"false", managedDockerfile, want{setupdefaults.ActionKeep, setupdefaults.ImageRepo, ".cenci/Dockerfile exists", ""}},
		{"true", managedDockerfile, want{setupdefaults.ActionKeep, setupdefaults.ImageRepo, "", ""}},
	}
	repoOf := map[string]string{}
	for _, f := range flagCases {
		repoOf[f.name] = f.repo
	}

	imageByState := map[setupdefaults.DockerfileState]map[string]setupdefaults.ImageChoice{}
	for _, tc := range cases {
		name := "flag " + tc.flag + ", dockerfile missing"
		if tc.dockerfile != "" {
			name = "flag " + tc.flag + ", dockerfile present"
		}
		t.Run(name, func(t *testing.T) {
			dir := sandboxRepoDir(t, repoOf[tc.flag], tc.dockerfile)
			in := fresh()
			in.Repo = b(repoOf[tc.flag])
			in.Facts.Dockerfile = dockerfileFact(dir)
			r := resolve(in)
			requireNotBlocked(t, r)

			if r.Sandbox.Dockerfile.Value != tc.want.action {
				t.Errorf("dockerfile action = %q, want %q", r.Sandbox.Dockerfile.Value, tc.want.action)
			}
			if r.Sandbox.Image.Value != tc.want.image {
				t.Errorf("image = %q, want %q", r.Sandbox.Image.Value, tc.want.image)
			}
			if !r.Sandbox.Image.Verified {
				t.Error("an image chosen from a known Dockerfile state must be Verified")
			}
			checkNote(t, "dockerfile action", r.Sandbox.Dockerfile.Note, tc.want.actionNote)
			checkNote(t, "image", r.Sandbox.Image.Note, tc.want.imageNote)

			// The reported image is the launcher's presence-based choice.
			launcherRepo := launcher.SelectImage(dir, repoSlug) != launcher.MonolithImage
			if reportsRepo := r.Sandbox.Image.Value == setupdefaults.ImageRepo; reportsRepo != launcherRepo {
				t.Errorf("setup reports repo image = %v, launcher.SelectImage selects a repo image = %v", reportsRepo, launcherRepo)
			}

			if imageByState[in.Facts.Dockerfile] == nil {
				imageByState[in.Facts.Dockerfile] = map[string]setupdefaults.ImageChoice{}
			}
			imageByState[in.Facts.Dockerfile][tc.flag] = r.Sandbox.Image.Value
		})
	}

	// The flag never moves the image: for each presence state it is the same for
	// all three flag values.
	for state, byFlag := range imageByState {
		if len(byFlag) != len(flagCases) {
			t.Errorf("state %q was checked for %d flag values, want %d", state, len(byFlag), len(flagCases))
		}
		var first setupdefaults.ImageChoice
		for _, image := range byFlag {
			if first == "" {
				first = image
			}
			if image != first {
				t.Errorf("state %q: image differs across sandbox.enabled values: %v", state, byFlag)
			}
		}
	}
}

func TestSandboxDecisionTable_MalformedFlagWithAMissingDockerfileNeverGenerates(t *testing.T) {
	// A flag that cannot be read is not "true": with the file missing the table
	// reads it as absent (propose nothing, shared image) and the malformed
	// diagnostic blocks the write.
	repos := map[string]string{
		"non-boolean enabled":      `{"sandbox":{"enabled":"yes"}}`,
		"null enabled":             `{"sandbox":{"enabled":null}}`,
		"case-variant Enabled":     `{"sandbox":{"Enabled":true}}`,
		"non-boolean legacy alias": `{"sandboxEnabled":"yes"}`,
	}
	for name, repo := range repos {
		t.Run(name, func(t *testing.T) {
			dir := sandboxRepoDir(t, repo, "")
			in := fresh()
			in.Repo = b(repo)
			in.Facts.Dockerfile = dockerfileFact(dir)
			if in.Facts.Dockerfile != setupdefaults.DockerfileMissing {
				t.Fatalf("fixture: Dockerfile fact = %q, want %q", in.Facts.Dockerfile, setupdefaults.DockerfileMissing)
			}
			r := resolve(in)

			if !r.Blocked() {
				t.Errorf("a malformed sandbox.enabled must produce a blocking diagnostic, got %+v", r.Diagnostics)
			}
			if r.Sandbox.Dockerfile.Value == setupdefaults.ActionGenerate {
				t.Fatal("a malformed sandbox.enabled must never propose generating .cenci/Dockerfile")
			}
			if r.Sandbox.Dockerfile.Value != setupdefaults.ActionNone {
				t.Errorf("dockerfile action = %q, want %q", r.Sandbox.Dockerfile.Value, setupdefaults.ActionNone)
			}
			if r.Sandbox.Image.Value != setupdefaults.ImageShared {
				t.Errorf("image = %q, want %q", r.Sandbox.Image.Value, setupdefaults.ImageShared)
			}
		})
	}
}

func checkNote(t *testing.T, what, got, wantSubstring string) {
	t.Helper()
	if wantSubstring == "" {
		if got != "" {
			t.Errorf("%s note = %q, want none", what, got)
		}
		return
	}
	if !strings.Contains(got, wantSubstring) {
		t.Errorf("%s note = %q, want it to contain %q", what, got, wantSubstring)
	}
}

func TestSandboxDecisionTable_OwnerMaintainedDockerfileIsNeverOverwritten(t *testing.T) {
	// The guarantee is structural, not content-sensitive: Resolve receives only the
	// presence fact, never the file's bytes, so it cannot tell an owner-maintained
	// file from a managed one. DockerfileAction has no overwrite value, and a
	// present file always resolves to keep. The content axis below therefore only
	// cross-checks the launcher side: HasRepoImage reports presence for both
	// contents, so the fact fed to Resolve is "present" either way.
	//
	// Every spelling of the flag, the legacy alias, the legacy file and a malformed
	// value: whatever the flag says, a present file is kept, never generated over.
	type repoInput struct {
		name   string
		repo   string // set as Inputs.Repo; "" leaves it nil
		legacy string // set as Inputs.RepoLegacy
	}
	inputs := []repoInput{
		{"flag absent", `{}`, ""},
		{"flag false", `{"sandbox":{"enabled":false}}`, ""},
		{"flag true", `{"sandbox":{"enabled":true}}`, ""},
		{"legacy alias true", `{"sandboxEnabled":true}`, ""},
		{"legacy alias false", `{"sandboxEnabled":false}`, ""},
		{"alias and canonical disagree", `{"sandboxEnabled":false,"sandbox":{"enabled":true}}`, ""},
		{"malformed flag", `{"sandbox":{"enabled":"yes"}}`, ""},
		{"case-variant flag", `{"sandbox":{"Enabled":true}}`, ""},
		{"legacy file true", "", `{"sandbox":{"enabled":true}}`},
	}
	facts := map[string]setupdefaults.Facts{"no facts": noFacts(), "all facts": allFacts()}
	overrides := map[string]setupdefaults.Overrides{
		"no overrides":     {},
		"sandbox declined": {NoSandbox: true},
		"everything on":    {Enroll: true, InheritHostPlugins: true, Components: []string{"cenci"}},
	}

	for contentName, content := range map[string]string{"owner file": ownerDockerfile, "managed file": managedDockerfile} {
		for _, input := range inputs {
			for factName, f := range facts {
				for overrideName, o := range overrides {
					t.Run(contentName+"/"+input.name+"/"+factName+"/"+overrideName, func(t *testing.T) {
						dir := sandboxRepoDir(t, input.repo, content)
						in := fresh()
						in.Repo, in.RepoLegacy = nil, nil
						if input.repo != "" {
							in.Repo = b(input.repo)
						}
						if input.legacy != "" {
							in.RepoLegacy = b(input.legacy)
						}
						in.Facts, in.Overrides = f, o
						if !launcher.HasRepoImage(dir) {
							t.Fatalf("launcher.HasRepoImage reports no repo image for the %s fixture", contentName)
						}
						in.Facts.Dockerfile = dockerfileFact(dir)
						r := resolve(in)

						if r.Sandbox.Dockerfile.Value != setupdefaults.ActionKeep {
							t.Fatalf("a present .cenci/Dockerfile resolves to %q, want %q", r.Sandbox.Dockerfile.Value, setupdefaults.ActionKeep)
						}
						if r.Sandbox.Image.Value != setupdefaults.ImageRepo {
							t.Errorf("image = %q, want %q for a present file", r.Sandbox.Image.Value, setupdefaults.ImageRepo)
						}
					})
				}
			}
		}
	}
}

func TestSandboxDecisionTable_UnknownDockerfileStateProposesNothing(t *testing.T) {
	states := map[string]setupdefaults.DockerfileState{
		"zero value":   setupdefaults.DockerfileUnknown,
		"out of set":   setupdefaults.DockerfileState("somewhere"),
		"wrong case":   setupdefaults.DockerfileState("Present"),
		"padded value": setupdefaults.DockerfileState(" missing"),
	}
	for stateName, state := range states {
		for _, flag := range flagCases {
			t.Run(stateName+"/flag "+flag.name, func(t *testing.T) {
				in := fresh()
				in.Repo = b(flag.repo)
				in.Facts.Dockerfile = state
				r := resolve(in)

				if r.Sandbox.Dockerfile.Value == setupdefaults.ActionGenerate {
					t.Fatal("an unknown Dockerfile state must never propose generating")
				}
				if r.Sandbox.Dockerfile.Value != "" || r.Sandbox.Dockerfile.Note == "" {
					t.Errorf("action = %+v, want no action and a note", r.Sandbox.Dockerfile)
				}
				if r.Sandbox.Image.Value != "" || r.Sandbox.Image.Verified || r.Sandbox.Image.Note == "" {
					t.Errorf("image = %+v, want empty, unverified and a note", r.Sandbox.Image)
				}
			})
		}
	}
}

func TestSandboxDecisionTable_ADeclinedSandboxDoesNotChangeTheImageChoice(t *testing.T) {
	// Overrides.NoSandbox is the run-level "launch without a sandbox"; it is not
	// sandbox.enabled and must leave the table alone.
	in := fresh()
	in.Repo = b(`{"sandbox":{"enabled":true}}`)
	in.Facts.Dockerfile = setupdefaults.DockerfileMissing
	want := resolve(in).Sandbox

	in.Overrides.NoSandbox = true
	got := resolve(in).Sandbox
	if got.Dockerfile != want.Dockerfile || got.Image != want.Image {
		t.Fatalf("NoSandbox changed the table: got %+v / %+v, want %+v / %+v", got.Dockerfile, got.Image, want.Dockerfile, want.Image)
	}
	if want.Dockerfile.Value != setupdefaults.ActionGenerate {
		t.Fatalf("control: true with no file must propose generating, got %q", want.Dockerfile.Value)
	}
}

// -- the Azure tool request is recorded apart from host consent -----------------

func TestSandboxAzure_ToolRequestIsRecordedApartFromHostConsent(t *testing.T) {
	t.Run("a request resolves to access off with the limitation reported", func(t *testing.T) {
		in := fresh()
		in.Repo = b(`{"sandbox":{"azure":true}}`)
		in.Facts = allFacts()
		r := resolve(in)

		requireSetting(t, "azure request", r.Sandbox.Azure, true, setupdefaults.SourceExisting)
		requireSetting(t, "azure consent", r.Sandbox.AzureConsent, false, setupdefaults.SourceDefault)
		if r.Sandbox.AzureConsent.Verified {
			t.Error("host consent is unavailable and must not be Verified")
		}
		if r.Sandbox.AzureEffective.Value || r.Sandbox.AzureEffective.Verified {
			t.Fatalf("azure access = %+v, want off and unverified", r.Sandbox.AzureEffective)
		}
		for _, want := range []string{"sandbox.azure", "sandboxAzure.repositories", "launcher", "Azure CLI", "not launch behaviour"} {
			if !strings.Contains(r.Sandbox.AzureEffective.Note, want) {
				t.Errorf("azure access note = %q, want it to mention %q", r.Sandbox.AzureEffective.Note, want)
			}
		}
		if want := "setup does not read the host grant yet"; !strings.Contains(r.Sandbox.AzureConsent.Note, want) {
			t.Errorf("host consent note = %q, want it to say %q", r.Sandbox.AzureConsent.Note, want)
		}
		for name, note := range map[string]string{"access": r.Sandbox.AzureEffective.Note, "consent": r.Sandbox.AzureConsent.Note} {
			if strings.Contains(note, "#1803") {
				t.Errorf("azure %s note = %q, still waits on #1803", name, note)
			}
		}
		requireNotBlocked(t, r)
	})

	t.Run("no request gives off and no limitation note", func(t *testing.T) {
		for name, repo := range map[string]string{"absent": `{}`, "explicit false": `{"sandbox":{"azure":false}}`} {
			in := fresh()
			in.Repo = b(repo)
			in.Facts = allFacts()
			r := resolve(in)
			if r.Sandbox.Azure.Value || r.Sandbox.AzureConsent.Value || r.Sandbox.AzureEffective.Value {
				t.Errorf("%s: azure request/consent/access = %v/%v/%v, want all off", name,
					r.Sandbox.Azure.Value, r.Sandbox.AzureConsent.Value, r.Sandbox.AzureEffective.Value)
			}
			if r.Sandbox.AzureEffective.Note != "" {
				t.Errorf("%s: azure access note = %q, want none when nothing was requested", name, r.Sandbox.AzureEffective.Note)
			}
		}
	})

	t.Run("nothing a fact, an override or another key says can widen consent or access", func(t *testing.T) {
		repos := []string{
			`{"sandbox":{"azure":true}}`,
			`{"sandbox":{"azure":true,"azureConsent":true,"azureEffective":true}}`,
			`{"sandbox":{"azure":true},"sandboxAzure":{"repositories":["Owner/Repo"]}}`,
			`{"sandbox":{"azure":1}}`,
			`{"sandbox":{"azure":null}}`,
		}
		hosts := []string{
			`{}`,
			`{"sandboxAzure":{"repositories":["Owner/Repo"]},"sandbox":true,"sandboxEnv":{"forward":["AZURE_CONFIG_DIR"]}}`,
		}
		for _, repo := range repos {
			for _, host := range hosts {
				for _, f := range []setupdefaults.Facts{noFacts(), allFacts()} {
					in := fresh()
					in.Repo, in.Host, in.Facts = b(repo), b(host), f
					in.Overrides = setupdefaults.Overrides{Enroll: true, InheritHostPlugins: true, Mode: setupdefaults.ModeEligibleAutomerge}
					r := resolve(in)
					if r.Sandbox.AzureConsent.Value || r.Sandbox.AzureConsent.Verified ||
						r.Sandbox.AzureEffective.Value || r.Sandbox.AzureEffective.Verified {
						t.Errorf("repo %s, host %s: consent %+v and access %+v must stay off", repo, host, r.Sandbox.AzureConsent, r.Sandbox.AzureEffective)
					}
				}
			}
		}
	})
}
