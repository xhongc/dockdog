package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func api2Request(token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	}
	res := httptest.NewRecorder()
	api(res, req)
	return res
}

func api2Setup(t *testing.T) string {
	t.Helper()
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	t.Setenv("DOCKDOG_BACKUP_KEY", "")
	token := createSession()
	t.Cleanup(func() { revokeSession(token) })
	return token
}

func api2Docker(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const api2DockerSuccess = `#!/bin/sh
case "$1 $2" in
  "images --format")
    echo '{"id":"sha256:abc","repository":"nginx","tag":"latest","size":"10MB","createdAt":"now"}'
    ;;
  "image inspect")
    echo '[{"Id":"sha256:local-config","RepoTags":["nginx:latest"],"RepoDigests":["example/app@sha256:index"],"Size":123,"Created":"now","Os":"linux","Architecture":"arm64","Config":{"Labels":{"a":"b"}}}]'
    ;;
  "manifest inspect")
    echo '[{"Descriptor":{"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}}},{"Descriptor":{"digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},"SchemaV2Manifest":{"config":{"digest":"sha256:local-config"}}}]'
    ;;
  "image rm") exit 0 ;;
  "image prune") echo "Deleted: sha256:abc" ;;
  "volume ls") echo '{"name":"vol1","driver":"local","mountpoint":"/var/lib/docker/volumes/vol1"}' ;;
  "volume inspect")
    echo '[{"Name":"vol1","Driver":"local","Mountpoint":"/mnt/vol1","CreatedAt":"now","Scope":"local","Labels":{"x":"y"}}]'
    ;;
  "volume create") exit 0 ;;
  "volume rm") exit 0 ;;
  "network ls") echo '{"id":"net1","name":"bridge","driver":"bridge","scope":"local"}' ;;
  "network inspect")
    echo '[{"Id":"net1","Name":"bridge","Driver":"bridge","Scope":"local","Internal":false,"Attachable":true,"IPAM":{"Config":[{"Subnet":"172.17.0.0/16"}]},"Labels":{"x":"y"},"Containers":{"c1":{"Name":"web"}}}]'
    ;;
  "network create") exit 0 ;;
  "network rm") exit 0 ;;
  "stats --no-stream")
    echo '{"Name":"web","CPUPerc":"1.00%","MemUsage":"10MiB / 1GiB","MemPerc":"1.00%"}'
    ;;
  "logs --tail") echo "container logs" ;;
  "ps -a") exit 0 ;;
  "pull"*) exit 0 ;;
  "start "*) exit 0 ;;
  "stop "*) exit 0 ;;
  "restart "*) exit 0 ;;
  "pause "*) exit 0 ;;
  "unpause "*) exit 0 ;;
  "kill "*) exit 0 ;;
  "rm -f") exit 0 ;;
  "compose -p")
    case " $* " in
      *" config --format json "*) echo '{"services":{"app":{"image":"nginx:alpine"}}}' ;;
      *) exit 0 ;;
    esac
    ;;
  *) exit 0 ;;
esac
`

const api2DockerFail = "#!/bin/sh\necho boom >&2\nexit 1\n"
const api2DockerBadJSON = "#!/bin/sh\necho not-json\n"

const api2DockerCompose = `#!/bin/sh
case " $* " in
  *' config --format json '*) echo '{"services":{"app":{"image":"nginx:alpine"}}}' ;;
  *) exit 0 ;;
esac
`

func api2TarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		data := []byte(content)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAPI2UnauthorizedAndStats(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	for _, path := range []string{"/api/stats", "/api/images", "/api/volumes", "/api/networks", "/api/backups", "/api/projects"} {
		if res := api2Request("", http.MethodGet, path, ""); res.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthorized status = %d", path, res.Code)
		}
	}
	token := api2Setup(t)
	api2Docker(t, api2DockerFail)
	if res := api2Request(token, http.MethodGet, "/api/stats", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "error") {
		t.Fatalf("stats failure response = %d %s", res.Code, res.Body.String())
	}
	api2Docker(t, api2DockerSuccess)
	res := api2Request(token, http.MethodGet, "/api/stats", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "web") {
		t.Fatalf("stats success response = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI2Images(t *testing.T) {
	token := api2Setup(t)

	api2Docker(t, api2DockerFail)
	if res := api2Request(token, http.MethodGet, "/api/images", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("images list failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/images/check?image=nginx:latest", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("image check failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/images/nginx/details", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("image details failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/images/prune", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("image prune failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/images/sha256:abc", ""); res.Code != http.StatusConflict {
		t.Fatalf("image delete failure = %d", res.Code)
	}

	api2Docker(t, api2DockerBadJSON)
	if res := api2Request(token, http.MethodGet, "/api/images", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("images list parse failure = %d", res.Code)
	}

	api2Docker(t, api2DockerSuccess)
	res := api2Request(token, http.MethodGet, "/api/images", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "nginx") {
		t.Fatalf("images list = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/images/check", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("image check empty = %d", res.Code)
	}
	res = api2Request(token, http.MethodGet, "/api/images/check?image=nginx:latest", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "updateAvailable") {
		t.Fatalf("image check success = %d %s", res.Code, res.Body.String())
	}
	res = api2Request(token, http.MethodGet, "/api/images/nginx:latest/details", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "local-config") {
		t.Fatalf("image details success = %d %s", res.Code, res.Body.String())
	}
	res = api2Request(token, http.MethodPost, "/api/images/prune", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Deleted") {
		t.Fatalf("image prune success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodDelete, "/api/images/sha256:abc", ""); res.Code != http.StatusOK {
		t.Fatalf("image delete success = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/images/-bad", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("image delete invalid id = %d", res.Code)
	}

	// bulk delete validation and outcomes
	if res := api2Request(token, http.MethodPost, "/api/images/bulk-delete", "{"); res.Code != http.StatusBadRequest {
		t.Fatalf("bulk delete bad json = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/images/bulk-delete", "{}"); res.Code != http.StatusBadRequest {
		t.Fatalf("bulk delete empty = %d", res.Code)
	}
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("id%d", i)
	}
	if res := api2Request(token, http.MethodPost, "/api/images/bulk-delete", fmt.Sprintf(`{"ids":%q}`, tooMany)); res.Code != http.StatusBadRequest {
		t.Fatalf("bulk delete too many = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/images/bulk-delete", `{"ids":["okid"]}`); res.Code != http.StatusOK {
		t.Fatalf("bulk delete success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodPost, "/api/images/bulk-delete", `{"ids":["-bad","okid"]}`); res.Code != http.StatusMultiStatus {
		t.Fatalf("bulk delete partial = %d %s", res.Code, res.Body.String())
	}

	// image pull validations
	for _, body := range []string{"{", `{"image":""}`, `{"image":" nginx"}`, `{"image":"nginx name"}`, `{"image":"-bad"}`} {
		if res := api2Request(token, http.MethodPost, "/api/images/pull", body); res.Code != http.StatusBadRequest {
			t.Fatalf("image pull invalid body %q = %d", body, res.Code)
		}
	}
	res = api2Request(token, http.MethodPost, "/api/images/pull", `{"image":"nginx:latest"}`)
	if res.Code != http.StatusAccepted || !strings.Contains(res.Body.String(), "jobId") {
		t.Fatalf("image pull success = %d %s", res.Code, res.Body.String())
	}
	time.Sleep(50 * time.Millisecond)

	// image pull job creation failure when the data directory is unusable
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", blocked)
	if res := api2Request(token, http.MethodPost, "/api/images/pull", `{"image":"nginx:latest"}`); res.Code != http.StatusInternalServerError {
		t.Fatalf("image pull job failure = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI2VolumesAndNetworks(t *testing.T) {
	token := api2Setup(t)

	api2Docker(t, api2DockerFail)
	if res := api2Request(token, http.MethodGet, "/api/volumes", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("volumes list failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/volumes", `{"name":"vol1"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("volume create failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/volumes/vol1/details", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("volume details failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/volumes/vol1", ""); res.Code != http.StatusConflict {
		t.Fatalf("volume delete failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/networks", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("networks list failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/networks", `{"name":"net1"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("network create failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/networks/net1/details", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("network details failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/networks/net1", ""); res.Code != http.StatusConflict {
		t.Fatalf("network delete failure = %d", res.Code)
	}

	api2Docker(t, api2DockerBadJSON)
	if res := api2Request(token, http.MethodGet, "/api/volumes", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("volumes list parse failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/networks", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("networks list parse failure = %d", res.Code)
	}

	api2Docker(t, api2DockerSuccess)
	if res := api2Request(token, http.MethodGet, "/api/volumes", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "vol1") {
		t.Fatalf("volumes list = %d %s", res.Code, res.Body.String())
	}
	for _, body := range []string{"{", `{"name":"../bad"}`} {
		if res := api2Request(token, http.MethodPost, "/api/volumes", body); res.Code != http.StatusBadRequest {
			t.Fatalf("volume create invalid %q = %d", body, res.Code)
		}
	}
	if res := api2Request(token, http.MethodPost, "/api/volumes", `{"name":"vol1"}`); res.Code != http.StatusCreated {
		t.Fatalf("volume create success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/volumes/vol1/details", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "vol1") {
		t.Fatalf("volume details success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/volumes/-bad/details", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("volume details invalid = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/volumes/-bad", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("volume delete invalid = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/volumes/vol1", ""); res.Code != http.StatusOK {
		t.Fatalf("volume delete success = %d %s", res.Code, res.Body.String())
	}

	if res := api2Request(token, http.MethodGet, "/api/networks", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "bridge") {
		t.Fatalf("networks list = %d %s", res.Code, res.Body.String())
	}
	for _, body := range []string{"{", `{"name":"net1","driver":"host"}`} {
		if res := api2Request(token, http.MethodPost, "/api/networks", body); res.Code != http.StatusBadRequest {
			t.Fatalf("network create invalid %q = %d", body, res.Code)
		}
	}
	if res := api2Request(token, http.MethodPost, "/api/networks", `{"name":"net1"}`); res.Code != http.StatusCreated {
		t.Fatalf("network create default driver = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodPost, "/api/networks", `{"name":"net2","driver":"overlay"}`); res.Code != http.StatusCreated {
		t.Fatalf("network create overlay = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/networks/net1/details", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "172.17") {
		t.Fatalf("network details success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/networks/-bad/details", ""); res.Code != http.StatusBadGateway {
		t.Fatalf("network details invalid = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/networks/-bad", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("network delete invalid = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/networks/net1", ""); res.Code != http.StatusOK {
		t.Fatalf("network delete success = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI2Backups(t *testing.T) {
	token := api2Setup(t)
	if res := api2Request(token, http.MethodGet, "/api/backups", ""); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "backups") {
		t.Fatalf("backups list = %d %s", res.Code, res.Body.String())
	}

	archive := api2TarGz(t, map[string]string{"nested/data.txt": "restored"})
	sum := sha256.Sum256(archive)
	if err := os.MkdirAll(backupsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	makeBackup := func(id, kind string, encrypted bool) volumeBackup {
		item := volumeBackup{ID: id, Kind: kind, Volume: "vol1", Size: int64(len(archive)), SHA256: fmt.Sprintf("%x", sum[:]), Encrypted: encrypted, CreatedAt: now}
		if err := insertVolumeBackup(item); err != nil {
			t.Fatal(err)
		}
		name := id + ".tar.gz"
		if encrypted {
			name += ".enc"
		}
		if err := os.WriteFile(filepath.Join(backupsDir(), name), archive, 0600); err != nil {
			t.Fatal(err)
		}
		return item
	}
	dirBackup := makeBackup("bkdir001", "directory", false)
	makeBackup("bkenc001", "directory", true)
	missingFile := volumeBackup{ID: "bkmiss01", Kind: "directory", Volume: "vol1", Size: 1, SHA256: "deadbeef", CreatedAt: now}
	if err := insertVolumeBackup(missingFile); err != nil {
		t.Fatal(err)
	}

	// download validation/errors
	if res := api2Request(token, http.MethodGet, "/api/backups/-bad/download", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("download invalid id = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/backups/nosuchid/download", ""); res.Code != http.StatusNotFound {
		t.Fatalf("download missing record = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/backups/bkmiss01/download", ""); res.Code != http.StatusNotFound {
		t.Fatalf("download missing file = %d", res.Code)
	}
	res := api2Request(token, http.MethodGet, "/api/backups/"+dirBackup.ID+"/download", "")
	if res.Code != http.StatusOK || !bytes.Equal(res.Body.Bytes(), archive) || res.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("download success = %d %q", res.Code, res.Header().Get("Content-Type"))
	}
	res = api2Request(token, http.MethodGet, "/api/backups/bkenc001/download", "")
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("encrypted download = %d %q", res.Code, res.Header().Get("Content-Type"))
	}

	// restore validation/errors
	if res := api2Request(token, http.MethodPost, "/api/backups/bkdir001/restore", "{"); res.Code != http.StatusBadRequest {
		t.Fatalf("restore bad json = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/backups/-bad/restore", `{"target":""}`); res.Code != http.StatusConflict {
		t.Fatalf("restore invalid id = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/backups/nosuchid/restore", `{"target":""}`); res.Code != http.StatusConflict {
		t.Fatalf("restore missing backup = %d", res.Code)
	}
	target := t.TempDir()
	res = api2Request(token, http.MethodPost, "/api/backups/"+dirBackup.ID+"/restore", fmt.Sprintf(`{"target":%q}`, target))
	if res.Code != http.StatusOK {
		t.Fatalf("restore success = %d %s", res.Code, res.Body.String())
	}
	restored, err := os.ReadFile(filepath.Join(target, "nested", "data.txt"))
	if err != nil || string(restored) != "restored" {
		t.Fatalf("restored content = %q, %v", restored, err)
	}
}

func TestAPI2Projects(t *testing.T) {
	token := api2Setup(t)
	api2Docker(t, api2DockerCompose)

	// import endpoint
	for _, body := range []string{"{", `{"name":"../escape","yaml":"services: {}"}`} {
		if res := api2Request(token, http.MethodPost, "/api/projects/import", body); res.Code != http.StatusBadRequest {
			t.Fatalf("import invalid %q = %d", body, res.Code)
		}
	}
	importBody := `{"name":"pending","yaml":"services: {app: {image: nginx:alpine}}"}`
	if res := api2Request(token, http.MethodPost, "/api/projects/import", importBody); res.Code != http.StatusCreated {
		t.Fatalf("import success = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/import", importBody); res.Code != http.StatusConflict {
		t.Fatalf("import duplicate = %d %s", res.Code, res.Body.String())
	}

	// list
	res := api2Request(token, http.MethodGet, "/api/projects", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "pending") {
		t.Fatalf("projects list = %d %s", res.Code, res.Body.String())
	}

	// auto-update
	if err := saveProject("proj1", "services:\n  app:\n    image: nginx:alpine\n", "KEY=value", "services: {}"); err != nil {
		t.Fatal(err)
	}
	if res := api2Request(token, http.MethodPut, "/api/projects/proj1/extra/auto-update", `{"autoUpdate":true}`); res.Code != http.StatusBadRequest {
		t.Fatalf("auto-update bad path = %d", res.Code)
	}
	for _, body := range []string{"{", "{}"} {
		if res := api2Request(token, http.MethodPut, "/api/projects/proj1/auto-update", body); res.Code != http.StatusBadRequest {
			t.Fatalf("auto-update invalid body %q = %d", body, res.Code)
		}
	}
	if res := api2Request(token, http.MethodPut, "/api/projects/missing1/auto-update", `{"autoUpdate":true}`); res.Code != http.StatusNotFound {
		t.Fatalf("auto-update missing project = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPut, "/api/projects/proj1/auto-update", `{"autoUpdate":false}`); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "false") {
		t.Fatalf("auto-update disable = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodPut, "/api/projects/proj1/auto-update", `{"autoUpdate":true}`); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "true") {
		t.Fatalf("auto-update enable = %d %s", res.Code, res.Body.String())
	}

	// export/config
	res = api2Request(token, http.MethodGet, "/api/projects/proj1/export", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Content-Disposition"), "proj1.json") || !strings.Contains(res.Body.String(), "KEY=value") {
		t.Fatalf("project export = %d %s", res.Code, res.Body.String())
	}
	res = api2Request(token, http.MethodGet, "/api/projects/proj1/config", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "KEY=value") || !strings.Contains(res.Body.String(), "services: {}") {
		t.Fatalf("project config = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/projects/missing1/export", ""); res.Code != http.StatusNotFound {
		t.Fatalf("project export missing = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/projects/missing1/config", ""); res.Code != http.StatusNotFound {
		t.Fatalf("project config missing = %d", res.Code)
	}

	// project actions
	if res := api2Request(token, http.MethodPost, "/api/projects/proj1/bad", `{"action":"start"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("action bad path = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/proj1/action", "{"); res.Code != http.StatusBadRequest {
		t.Fatalf("action bad json = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/missing1/action", `{"action":"start"}`); res.Code != http.StatusNotFound {
		t.Fatalf("action missing project = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/proj1/action", `{"action":"pause"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("action unsupported = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/proj1/action", `{"action":"rollback"}`); res.Code != http.StatusConflict {
		t.Fatalf("action rollback without previous = %d", res.Code)
	}
	res = api2Request(token, http.MethodPost, "/api/projects/proj1/action", `{"action":"start"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "start") {
		t.Fatalf("action start success = %d %s", res.Code, res.Body.String())
	}

	// delete projects
	if res := api2Request(token, http.MethodDelete, "/api/projects/..", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("delete invalid name = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/projects/missing1", ""); res.Code != http.StatusNotFound {
		t.Fatalf("delete missing project = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/projects/proj1", ""); res.Code != http.StatusConflict {
		t.Fatalf("delete deployed project = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/projects/pending", ""); res.Code != http.StatusOK {
		t.Fatalf("delete imported project = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodDelete, "/api/projects/pending", ""); res.Code != http.StatusNotFound {
		t.Fatalf("delete pending twice = %d", res.Code)
	}
}

func TestAPI2ContainersAndCompose(t *testing.T) {
	token := api2Setup(t)
	api2Docker(t, api2DockerSuccess)

	if res := api2Request(token, http.MethodGet, "/api/containers/", ""); res.Code != http.StatusBadRequest {
		t.Fatalf("containers missing id = %d", res.Code)
	}
	res := api2Request(token, http.MethodGet, "/api/containers/abc/logs", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "container logs") {
		t.Fatalf("container logs = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodGet, "/api/containers/abc/unknown", ""); res.Code != http.StatusNotFound {
		t.Fatalf("container unknown subpath = %d", res.Code)
	}
	for _, action := range []string{"start", "stop", "restart", "pause", "unpause", "kill"} {
		if res := api2Request(token, http.MethodPost, "/api/containers/abc/"+action, ""); res.Code != http.StatusOK {
			t.Fatalf("container action %s = %d %s", action, res.Code, res.Body.String())
		}
	}
	if res := api2Request(token, http.MethodPost, "/api/containers/abc/actions", ""); res.Code != http.StatusNotFound {
		t.Fatalf("container unknown action = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/containers/abc", ""); res.Code != http.StatusOK {
		t.Fatalf("container delete = %d %s", res.Code, res.Body.String())
	}
	// plain request to terminal route hits websocket upgrade failure path
	if res := api2Request(token, http.MethodGet, "/api/containers/abc/terminal", ""); res.Code < 400 {
		t.Fatalf("terminal plain request = %d", res.Code)
	}

	api2Docker(t, api2DockerFail)
	if res := api2Request(token, http.MethodGet, "/api/containers/abc/logs", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("container logs failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/containers/abc/start", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("container action failure = %d", res.Code)
	}
	if res := api2Request(token, http.MethodDelete, "/api/containers/abc", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("container delete failure = %d", res.Code)
	}

	// compose endpoint
	if res := api2Request(token, http.MethodPost, "/api/compose", "{"); res.Code != http.StatusBadRequest {
		t.Fatalf("compose bad json = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/compose", `{"name":"../escape","yaml":"services: {}"}`); res.Code != http.StatusBadRequest {
		t.Fatalf("compose invalid name = %d", res.Code)
	}
}

func TestAPI2ImagePullFailureJob(t *testing.T) {
	token := api2Setup(t)
	api2Docker(t, api2DockerFail)
	res := api2Request(token, http.MethodPost, "/api/images/pull", `{"image":"nginx:latest"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("image pull accepted = %d %s", res.Code, res.Body.String())
	}
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || payload.ID == "" {
		t.Fatalf("image pull response = %s, %v", res.Body.String(), err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if item, ok := getJob(payload.ID); ok && item.Status == "failed" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("image pull job did not record failure: %+v", payload)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAPI2ProjectComposeConfigError(t *testing.T) {
	token := api2Setup(t)
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TABLE projects`,
		`CREATE VIEW projects AS SELECT 'p1' AS name, 'services: {}' AS yaml`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"export", "config"} {
		res := api2Request(token, http.MethodGet, "/api/projects/p1/"+suffix, "")
		if res.Code != http.StatusInternalServerError {
			t.Fatalf("project %s compose config error = %d %s", suffix, res.Code, res.Body.String())
		}
	}
}

func TestAPI2DatabaseErrorBranches(t *testing.T) {
	token := api2Setup(t)
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", blocked)

	if res := api2Request(token, http.MethodGet, "/api/backups", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("backups db error = %d", res.Code)
	}
	if res := api2Request(token, http.MethodGet, "/api/projects", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("projects db error = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPost, "/api/projects/import", `{"name":"demo","yaml":"services: {}"}`); res.Code != http.StatusInternalServerError {
		t.Fatalf("import db error = %d %s", res.Code, res.Body.String())
	}
	if res := api2Request(token, http.MethodDelete, "/api/projects/demo", ""); res.Code != http.StatusInternalServerError {
		t.Fatalf("delete db error = %d", res.Code)
	}
	if res := api2Request(token, http.MethodPut, "/api/projects/demo/auto-update", `{"autoUpdate":true}`); res.Code != http.StatusNotFound {
		t.Fatalf("auto-update db error = %d", res.Code)
	}
}
