package plugin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
)

type artifact struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type outputDir struct {
	workspace, owner, turn string
}

func workspacePath(s AppSettings) string {
	if s.WorkspacePath != "" {
		return s.WorkspacePath
	}
	return filepath.Join(os.TempDir(), "zcode-workspace")
}

// Only the server selects the owner and creates turn IDs. No client-supplied
// paths are joined to the workspace.
func outputOwner(pc backend.PluginContext) string {
	if pc.User == nil || pc.User.Login == "" {
		return ""
	}
	return fmt.Sprintf("%d-%x", pc.OrgID, sha256.Sum256([]byte(pc.User.Login)))
}

func newOutput(s AppSettings, pc backend.PluginContext) (outputDir, error) {
	d := outputDir{workspace: workspacePath(s), owner: outputOwner(pc)}
	if d.owner == "" {
		return d, fmt.Errorf("下载产物需要登录 Grafana")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return d, err
	}
	d.turn = hex.EncodeToString(id[:])
	if err := os.MkdirAll(d.workspace, 0700); err != nil {
		return d, err
	}
	dir, err := d.open(true)
	if err != nil {
		return d, err
	}
	return d, dir.Close()
}

func (d outputDir) path() string {
	return filepath.Join(d.workspace, "output", d.owner, d.turn)
}

func validFilename(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\") &&
		utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (d outputDir) collect(markdown string) ([]artifact, error) {
	dir, err := d.open(false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if markdown != "" {
		// Exclusive create prevents overwriting a model-generated report.
		if err := saveMarkdown(dir, markdown); err != nil {
			return nil, err
		}
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var files []artifact
	for _, e := range entries {
		if !validFilename(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		f, size, err := openArtifact(dir, e.Name())
		if err != nil {
			continue
		}
		f.Close()
		id := d.turn + "/" + base64.RawURLEncoding.EncodeToString([]byte(e.Name()))
		files = append(files, artifact{ID: id, Name: e.Name(), Size: size})
	}

	return files, nil
}

func downloadArtifact(req *backend.CallResourceRequest, sender backend.CallResourceResponseSender, s AppSettings, id string) error {
	if req.Method != http.MethodGet {
		return sendJSON(sender, 405, map[string]string{"error": "GET required"})
	}
	missing := func() error {
		return sendJSON(sender, 404, map[string]string{"error": "文件不存在或无权访问"})
	}
	turn, encoded, _ := strings.Cut(id, "/")
	owner := outputOwner(req.PluginContext)
	if _, err := hex.DecodeString(turn); err != nil || len(turn) != 32 || owner == "" {
		return missing()
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	name := string(raw)
	if err != nil || !validFilename(name) {
		return missing()
	}
	d := outputDir{workspacePath(s), owner, turn}
	dir, err := d.open(false)
	if err != nil {
		return missing()
	}
	defer dir.Close()
	f, size, err := openArtifact(dir, name)
	if err != nil {
		return missing()
	}
	defer f.Close()
	headers := map[string][]string{
		"Content-Type":           {"application/octet-stream"},
		"Content-Disposition":    {mime.FormatMediaType("attachment", map[string]string{"filename": name})},
		"Cache-Control":          {"private, no-store"},
		"X-Content-Type-Options": {"nosniff"},
	}
	// Keep each Grafana gRPC frame small, including for large binary files.
	for {
		buf := make([]byte, min(size, 256*1024))
		if _, err := io.ReadFull(f, buf); err != nil {
			return err
		}
		if err := sender.Send(&backend.CallResourceResponse{Status: 200, Headers: headers, Body: buf}); err != nil {
			return err
		}
		headers = nil
		size -= int64(len(buf))
		if size == 0 {
			return nil
		}
	}
}
