package deploy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The deploy state lives in ~/.effortless-aws/<project>-<stage>/: the
// manifest of what was deployed, the deploy log, and the bundles — what
// `eff status` reads and what a person inspects when a Lambda misbehaves.

// StateRoot is the state directory for all projects.
func StateRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".effortless-aws"
	}
	return filepath.Join(home, ".effortless-aws")
}

// StateDir is one project stage's state directory.
func StateDir(project, stage string) string {
	return filepath.Join(StateRoot(), project+"-"+stage)
}

// ManifestHandler is one handler in the manifest.
type ManifestHandler struct {
	Type        string `json:"type"`
	Status      string `json:"status,omitempty"`
	BundleSize  int    `json:"bundleSize,omitempty"`
	FunctionArn string `json:"functionArn,omitempty"`
	URL         string `json:"url,omitempty"`
	TableArn    string `json:"tableArn,omitempty"`
	QueueURL    string `json:"queueUrl,omitempty"`
	BucketName  string `json:"bucketName,omitempty"`
	Schedule    string `json:"schedule,omitempty"`
}

// ManifestLayer is the layer version the deploy used.
type ManifestLayer struct {
	Arn     string `json:"arn"`
	Version int64  `json:"version"`
}

// Manifest is what a deploy left behind.
type Manifest struct {
	DeployedAt string                     `json:"deployedAt"`
	Project    string                     `json:"project"`
	Stage      string                     `json:"stage"`
	Region     string                     `json:"region"`
	ProjectDir string                     `json:"projectDir"`
	GitSha     string                     `json:"gitSha,omitempty"`
	Layer      *ManifestLayer             `json:"layer,omitempty"`
	Handlers   map[string]ManifestHandler `json:"handlers"`
}

func gitSha(projectDir string) string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = projectDir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// manifestType is the short type name the manifest has always used.
func manifestType(t string) string {
	if t == "staticSite" {
		return "site"
	}
	return t
}

// writeState writes the manifest, the deploy log and the bundles.
func writeState(in *Input, stage string, results []*HandlerResult, layer *ManifestLayer, report *Reporter) error {
	dir := StateDir(in.Project, stage)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	manifest := Manifest{
		DeployedAt: time.Now().UTC().Format(time.RFC3339Nano), Project: in.Project, Stage: stage, Region: in.Region,
		ProjectDir: in.ProjectDir, GitSha: gitSha(in.ProjectDir), Layer: layer, Handlers: map[string]ManifestHandler{},
	}
	for _, r := range results {
		manifest.Handlers[r.ExportName] = ManifestHandler{
			Type: manifestType(string(r.Type)), Status: string(r.Status), BundleSize: r.BundleSize, FunctionArn: r.FunctionArn,
			URL: r.URL, TableArn: r.TableArn, QueueURL: r.QueueURL, BucketName: r.BucketName, Schedule: r.Schedule,
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	report.mu.Lock()
	defer report.mu.Unlock()
	if len(report.log) > 0 {
		if err := os.WriteFile(filepath.Join(dir, "deploy.log"), []byte(strings.Join(report.log, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	if len(report.bundles) > 0 {
		handlers := filepath.Join(dir, "handlers")
		if err := os.MkdirAll(handlers, 0o755); err != nil {
			return err
		}
		for name, code := range report.bundles {
			if err := os.WriteFile(filepath.Join(handlers, name+".mjs"), []byte(code), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadManifest reads a project stage's manifest; nil when there is none.
func ReadManifest(project, stage string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(StateDir(project, stage), "manifest.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
