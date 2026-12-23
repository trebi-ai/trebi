package speech

import (
	"runtime"

	atb "github.com/trebi-ai/agent-toolbed"
)

// programDigests holds the SHA-256 of each program archive of the release
// speech-1. A platform with an empty digest has no speech.
var programDigests = map[atb.Platform]string{ //nolint:gochecknoglobals // pinned release facts
	"darwin-arm64": "",
	"darwin-amd64": "",
	"linux-amd64":  "",
	"linux-arm64":  "",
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
	for platform, sum := range programDigests {
		p.Program[platform] = atb.Asset{URL: programRelease + string(platform) + ".tar.gz", SHA256: sum}
	}
	return p
}
