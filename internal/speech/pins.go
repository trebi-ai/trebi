package speech

import (
	"runtime"

	atb "github.com/trebi-ai/agent-toolbed"
)

// programDigests holds the SHA-256 of each program archive of the release
// speech-1. A platform with no digest has no speech.
var programDigests = map[atb.Platform]string{ //nolint:gochecknoglobals // pinned release facts
	"darwin-arm64": "20a95917b082f00ce10ec1931ad46bd021984d1baba91e12969ed99dde7570cb",
	"darwin-amd64": "83b6a093209349f77544e25761dd9fe4d1bf9b4990a886203c6c555aefdd95b2",
	"linux-amd64":  "6d5310a03dc39457c4c1208c5eb6e3d1327902437d08263d44caf7a706cb194c",
	"linux-arm64":  "0793bc1a56352f1365eaf745fc3c5aaeffc3a52f27dcece5e635d44b697b13fe",
}

const (
	programRelease = "https://github.com/trebi-ai/trebi/releases/download/speech-1/whisper-"
	programVersion = "1.9.6" // of whisper.cpp
)

// Pins says what Trebi downloads for speech on one platform.
type Pins struct {
	Platform    atb.Platform
	Program     map[atb.Platform]atb.Asset
	ModelURL    string
	ModelSHA256 string
	ModelBytes  int64
	// SlowFirstRun marks a program that compiles its shaders on its first run.
	SlowFirstRun bool
}

// DefaultPins gives the pins of this machine.
func DefaultPins() Pins {
	p := Pins{
		Platform:    atb.Platform(runtime.GOOS + "-" + runtime.GOARCH),
		Program:     map[atb.Platform]atb.Asset{},
		ModelURL:    "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-small-q5_1.bin",
		ModelSHA256: "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb",
		ModelBytes:  190085487,
	}
	// Only this program has Metal (trebi-pro scripts/speech-runtime.sh).
	p.SlowFirstRun = p.Platform == "darwin-arm64"
	for platform, sum := range programDigests {
		p.Program[platform] = atb.Asset{URL: programRelease + string(platform) + ".tar.gz", SHA256: sum}
	}
	return p
}
