package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"
)

var buildVersion, buildRevision = buildIdentity(debug.ReadBuildInfo())

// buildIdentity returns the main module version and VCS revision of the
// running executable; unknown values are empty and a modified tree marks the
// revision "+dirty".
func buildIdentity(info *debug.BuildInfo, ok bool) (version, revision string) {
	if !ok {
		return "", ""
	}
	if info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
	dirty := false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			dirty = setting.Value == "true"
		}
	}
	if dirty && revision != "" {
		revision += "+dirty"
	}
	return version, revision
}

type RuntimeInfo struct {
	ArtifactDirectory string `json:"artifactDirectory,omitempty"`
	Product           string `json:"product"`
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	Thinking          string `json:"thinking,omitempty"`
	CacheRetention    string `json:"cacheRetention,omitempty"`
	OS                string `json:"os"`
	Architecture      string `json:"architecture"`
	WorkingDirectory  string `json:"workingDirectory"`
	Python            string `json:"python"`
	Execution         string `json:"execution"`
	BuildVersion      string `json:"buildVersion,omitempty"`
	BuildRevision     string `json:"buildRevision,omitempty"`
	// Conversation is the conversation that asked; set by runtime.info only.
	Conversation string `json:"conversation,omitempty"`
	// ProjectInstructions lists the files projected into the prompt; empty without a conversation cwd.
	ProjectInstructions []string `json:"projectInstructions,omitempty"`
}

func runtimeInfo(config Config) RuntimeInfo {
	directory, _ := os.Getwd()
	if config.WorkingDirectory != "" {
		directory = config.WorkingDirectory
	}
	return RuntimeInfo{ArtifactDirectory: config.ArtifactDirectory, Product: "Stead", Provider: config.Provider, Model: config.Model, Thinking: config.Thinking, CacheRetention: config.CacheRetention, OS: runtime.GOOS, Architecture: runtime.GOARCH, WorkingDirectory: directory, Python: config.Python, Execution: "local host process with owner permissions; not a sandbox", BuildVersion: buildVersion, BuildRevision: buildRevision}
}

// runtimeReport lists the instruction files pinned for the current run.
func runtimeReport(ctx context.Context, config Config) RuntimeInfo {
	info := runtimeInfo(config)
	info.ProjectInstructions = pinnedProjectInstructions(ctx, config.WorkingDirectory).paths
	return info
}

// runtimePrompt is built once per run. The date has day granularity so the
// prompt prefix stays cacheable across the runs of one day.
func runtimePrompt(config Config) string {
	now := time.Now()
	return runtimeFacts(config, fmt.Sprintf("Local date at run start: %s; time zone: %s. Use Python for the exact current time.\n", now.Format("2006-01-02 (Monday)"), now.Format("MST (UTC-07:00)")))
}

// runtimeFacts renders the runtime facts with the clock line, if any, after
// the Python executable.
func runtimeFacts(config Config, clock string) string {
	info := runtimeInfo(config)
	return fmt.Sprintf("\n\n# Current runtime facts (host configuration, authoritative)\nProduct: %s\nModel: %s/%s\nHost: %s/%s\nExecution: %s\nInitial working directory: %s\nPython executable: %s\n%sThese facts override earlier conversation claims about the current model or lack of host access. stead.call(\"runtime.info\") returns the current configuration. Python can read permitted local files and launch host executables; a missing command is a PATH/install diagnostic, not proof of isolation. Never invent which executable ran or claim success without its result.\n", info.Product, info.Provider, info.Model, info.OS, info.Architecture, info.Execution, info.WorkingDirectory, info.Python, clock)
}
