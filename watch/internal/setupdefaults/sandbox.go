package setupdefaults

// The sandbox decision table (#1808).
//
// `sandbox.enabled` controls only whether setup proposes generating
// `.cenci/Dockerfile`. The launcher chooses its image by whether that file
// exists (`launcher.SelectImage`), whatever the flag says, so the image reported
// here follows the file and never the flag.

// DockerfileState is whether `.cenci/Dockerfile` exists, as a detector reports
// it. The zero value is unknown: a caller that did not look is never read as
// "missing".
type DockerfileState string

const (
	DockerfileUnknown DockerfileState = ""
	DockerfileMissing DockerfileState = "missing"
	DockerfilePresent DockerfileState = "present"
)

// DockerfileAction is what setup proposes for `.cenci/Dockerfile`. The zero value
// proposes nothing because the state was not known. There is no overwrite value:
// an existing file is kept whatever it holds.
type DockerfileAction string

const (
	ActionGenerate DockerfileAction = "generate"
	ActionKeep     DockerfileAction = "keep"
	ActionNone     DockerfileAction = "none"
)

// ImageChoice is the image the launcher selects. The zero value is unknown.
type ImageChoice string

const (
	ImageRepo   ImageChoice = "repo"
	ImageShared ImageChoice = "shared"
)

const (
	noteDockerfileUnknown = "whether .cenci/Dockerfile exists could not be verified: nothing is proposed"
	noteImageUnknown      = "whether .cenci/Dockerfile exists could not be verified: the image choice is unknown"
	noteDisagreement      = "sandbox.enabled is false but .cenci/Dockerfile exists: the launcher uses the file and setup keeps it"
	noteGeneratedPending  = "the shared image is used until the generated file merges"

	noteAzureConsent = "host consent for Azure credentials is not recorded: setup does not read the host grant yet"
	noteAzureAccess  = "the sandbox.azure request is not granted here: setup does not read the host grant yet. " +
		"The launcher decides on its own and stages credentials only with the sandboxAzure.repositories host grant " +
		"and an image that provides the Azure CLI, so this off is not launch behaviour"
)

// decideDockerfile maps sandbox.enabled and the Dockerfile fact to the proposed
// action and the launcher's image choice.
//
//	flag \ file       missing              present
//	absent            none, shared         keep, repo
//	false             none, shared         keep, repo (a note: the flag disagrees)
//	true              generate, shared     keep, repo
//
// An unknown or out-of-set state proposes nothing and leaves the image unknown
// and unverified, with a note; it never collapses into the missing row.
func decideDockerfile(enabled Setting[Tri], state DockerfileState) (Setting[DockerfileAction], Setting[ImageChoice]) {
	switch state {
	case DockerfilePresent:
		action := Setting[DockerfileAction]{Value: ActionKeep, Source: SourceDetected}
		if enabled.Value == TriFalse {
			action.Note = noteDisagreement
		}
		return action, Setting[ImageChoice]{Value: ImageRepo, Source: SourceDetected, Verified: true}
	case DockerfileMissing:
		action := Setting[DockerfileAction]{Value: ActionNone, Source: enabled.Source}
		image := Setting[ImageChoice]{Value: ImageShared, Source: SourceDetected, Verified: true}
		if enabled.Value == TriTrue {
			action.Value = ActionGenerate
			image.Note = noteGeneratedPending
		}
		return action, image
	default:
		return Setting[DockerfileAction]{Source: SourceDefault, Note: noteDockerfileUnknown},
			Setting[ImageChoice]{Source: SourceDefault, Note: noteImageUnknown}
	}
}

// azureAccess records host consent apart from the project's tool request and
// resolves the access the request would get. Both are off: setup does not read
// the host grant yet, no fact or repository key can grant access, and an
// unverifiable capability is never granted. The launcher decides on its own. The
// request only decides whether the limitation is worth reporting.
func azureAccess(request Setting[bool]) (consent, effective Setting[bool]) {
	consent = Setting[bool]{Source: SourceDefault, Note: noteAzureConsent}
	effective = Setting[bool]{Source: request.Source}
	if request.Value {
		effective.Source, effective.Note = SourceDetected, noteAzureAccess
	}
	return consent, effective
}
