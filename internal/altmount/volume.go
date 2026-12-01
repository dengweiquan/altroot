package altmount

// Set, snapshot and volume resolution for mounts.
//
// Resolution order is fixed: a set name plus a snapshot alias
// first resolves to a FIXED snapshot ID (latest, or the exact
// ID given), and only then is a pin taken for that ID —
// pinning an alias would protect a moving target. The pin is
// created before the snapshot manifest is read, so nothing
// can delete the snapshot between resolution and use.
//
// A set name may exist in both namespaces (a whole-system set
// at <data>/<name> and a file set at <data>/filesets/<name>);
// without an explicit --type that is an ambiguity error, not
// a guess. Snapshot aliases are "" or "latest" (the latest
// snapshot) or an exact snapshot ID; prefix matching is not
// offered, because a prefix could resolve differently as new
// snapshots land.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
)

// PrepareRequiredError tells the operator that a volume has
// no usable index and needs an explicit `altmount prepare`
// (full scan) before it can be mounted. It is never a silent
// fallback: mounts fail loudly instead of rescanning on
// every read.
type PrepareRequiredError struct {
	Volume string
	Reason string
}

func (e *PrepareRequiredError) Error() string {
	return fmt.Sprintf("卷 %s 没有可用的挂载索引（%s），请先运行 altmount prepare 生成索引后再挂载", e.Volume, e.Reason)
}

// UnsupportedVolumeError marks a volume that can never be
// mounted in v1: whole-stream gzip (blob) payloads have no
// random-access index, so no positioned read is possible.
type UnsupportedVolumeError struct {
	Volume string
	Reason string
}

func (e *UnsupportedVolumeError) Error() string {
	return fmt.Sprintf("卷 %s 不支持挂载：%s", e.Volume, e.Reason)
}

// ResolvedSet is a set name resolved to a fixed snapshot.
type ResolvedSet struct {
	Kind     string // "sys" | "fs"
	Set      string
	Snapshot string // fixed snapshot ID
}

// ResolveSet resolves a set name + snapshot alias to a fixed
// snapshot ID. kindHint is "" (auto), "sys" or "fs".
func ResolveSet(data, name, alias, kindHint string) (*ResolvedSet, error) {
	if !backup.ValidName(name) {
		return nil, fmt.Errorf("备份集名不合法: %q", name)
	}
	if fi, err := os.Stat(data); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("数据目录不存在或不是目录: %s", data)
	}
	kind := kindHint
	if kind == "" {
		sysExists := fileExists(filepath.Join(data, name, "manifest.json"))
		fsExists := fileExists(filepath.Join(data, "filesets", name, "manifest.json"))
		switch {
		case sysExists && fsExists:
			return nil, fmt.Errorf("备份集 %q 在整盘与文件集两个命名空间都存在，请用 --type sys|fs 明确指定", name)
		case sysExists:
			kind = "sys"
		case fsExists:
			kind = "fs"
		default:
			return nil, fmt.Errorf("备份集 %q 不存在", name)
		}
	} else if kind != "sys" && kind != "fs" {
		return nil, fmt.Errorf("--type 只能是 sys|fs（收到 %q）", kindHint)
	}

	if alias == "" || alias == "latest" {
		id, err := latestSnapshotID(data, kind, name)
		if err != nil {
			return nil, err
		}
		return &ResolvedSet{Kind: kind, Set: name, Snapshot: id}, nil
	}
	if !backup.ValidSnapshotID(alias) {
		return nil, fmt.Errorf("快照 ID 不合法: %q", alias)
	}
	// The snapshot must exist (its manifest readable).
	if _, _, err := readSnapshotManifest(data, kind, name, alias); err != nil {
		return nil, fmt.Errorf("快照 %q 不存在: %v", alias, err)
	}
	return &ResolvedSet{Kind: kind, Set: name, Snapshot: alias}, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// latestSnapshotID mirrors the server's latest-snapshot
// derivation: the stamped Snapshot field, else the legacy ID
// from creation time, else the manifest file's mtime.
func latestSnapshotID(data, kind, name string) (string, error) {
	var raw []byte
	var err error
	if kind == "sys" {
		raw, err = os.ReadFile(filepath.Join(data, name, "manifest.json"))
	} else {
		raw, err = os.ReadFile(filepath.Join(data, "filesets", name, "manifest.json"))
	}
	if err != nil {
		return "", fmt.Errorf("读最新清单失败: %v", err)
	}
	if kind == "sys" {
		var m backup.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return "", fmt.Errorf("最新清单无法解析: %v", err)
		}
		if m.Snapshot != "" {
			return m.Snapshot, nil
		}
		if id := backup.LegacySnapshotID(m.CreatedAt); id != "" {
			return id, nil
		}
	} else {
		var m backup.FilesetManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return "", fmt.Errorf("最新清单无法解析: %v", err)
		}
		if m.Snapshot != "" {
			return m.Snapshot, nil
		}
		if id := backup.LegacySnapshotID(m.CreatedAt); id != "" {
			return id, nil
		}
	}
	// Fall back to the manifest file's mtime.
	var manPath string
	if kind == "sys" {
		manPath = filepath.Join(data, name, "manifest.json")
	} else {
		manPath = filepath.Join(data, "filesets", name, "manifest.json")
	}
	if fi, err := os.Stat(manPath); err == nil {
		return backup.SnapshotID(fi.ModTime()), nil
	}
	return "", fmt.Errorf("无法确定最新快照")
}

// readSnapshotManifest returns a snapshot's manifest bytes,
// parsed manifest, and the snapshot directory ("" for legacy
// snapshots, which have no materialized directory).
func readSnapshotManifest(data, kind, name, id string) ([]byte, any, error) {
	if kind == "sys" {
		p := filepath.Join(data, name, "snapshots", id, "manifest.json")
		raw, err := os.ReadFile(p)
		if err == nil {
			var m backup.Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, nil, err
			}
			return raw, &m, nil
		}
		// Legacy fallback: no snapshots/ dir, and id is the
		// derived latest ID — the set manifest IS the snapshot.
		if ids, _ := os.ReadDir(filepath.Join(data, name, "snapshots")); len(ids) == 0 {
			latest, lerr := latestSnapshotID(data, kind, name)
			if lerr == nil && latest == id {
				raw, err := os.ReadFile(filepath.Join(data, name, "manifest.json"))
				if err != nil {
					return nil, nil, err
				}
				var m backup.Manifest
				if err := json.Unmarshal(raw, &m); err != nil {
					return nil, nil, err
				}
				return raw, &m, nil
			}
		}
		return nil, nil, os.ErrNotExist
	}
	p := filepath.Join(data, "filesets", name, "snapshots", id+".json")
	raw, err := os.ReadFile(p)
	if err == nil {
		var m backup.FilesetManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, nil, err
		}
		return raw, &m, nil
	}
	if ids, _ := os.ReadDir(filepath.Join(data, "filesets", name, "snapshots")); len(ids) == 0 {
		latest, lerr := latestSnapshotID(data, kind, name)
		if lerr == nil && latest == id {
			raw, err := os.ReadFile(filepath.Join(data, "filesets", name, "manifest.json"))
			if err != nil {
				return nil, nil, err
			}
			var m backup.FilesetManifest
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, nil, err
			}
			return raw, &m, nil
		}
	}
	return nil, nil, os.ErrNotExist
}

// snapshotDir returns a snapshot's materialized directory,
// or "" for legacy snapshots.
func snapshotDir(data, kind, name, id string) string {
	if kind == "sys" {
		p := filepath.Join(data, name, "snapshots", id)
		if fi, err := os.Stat(filepath.Join(p, "manifest.json")); err == nil && !fi.IsDir() {
			return p
		}
		return ""
	}
	return "" // file sets have no per-snapshot directory
}

// Volume is one mountable volume of a resolved snapshot.
type Volume struct {
	Display string // whole-set mount subdir: lv-<lv>, boot, esp
	Payload string // payload file name (sys only)
	Index   *MountIndex
	Stream  *ChunkStream // CAS volumes: shared tar stream
}

// volumeDisplayName maps a payload to its mount subdir name.
func volumeDisplayName(f backup.FileInfo) string {
	switch f.Kind {
	case "boot":
		return "boot"
	case "esp":
		return "esp"
	default: // "lv"
		return "lv-" + f.LV
	}
}

// LoadSysVolumes resolves a whole-system snapshot's volumes
// and loads each volume's mount index (sidecar, then catalog
// fast path; anything else is a PrepareRequiredError).
// Blob (whole-stream gzip) payloads are refused outright:
// they have no random-access index and v1 cannot mount them.
//
// only scopes the load to one volume (Display name or payload
// file name, the same predicate prepare uses): a single-volume
// mount must not be blocked by an unrelated volume's broken
// index. only == "" loads every volume, as before. When only
// names no volume, the error still lists the available ones.
func LoadSysVolumes(data string, rs *ResolvedSet, store *ChunkStore, cache *BlockCache, m *Metrics, logf func(string, ...any), only string) ([]*Volume, error) {
	raw, parsed, err := readSnapshotManifest(data, "sys", rs.Set, rs.Snapshot)
	if err != nil {
		return nil, fmt.Errorf("读快照清单失败: %v", err)
	}
	man, ok := parsed.(*backup.Manifest)
	if !ok {
		return nil, fmt.Errorf("快照清单类型错误")
	}
	manSHA := manifestSHA(raw)
	snapDir := snapshotDir(data, "sys", rs.Set, rs.Snapshot)
	var vols []*Volume
	var names []string
	matched := false
	for i := range man.Files {
		f := man.Files[i]
		names = append(names, volumeDisplayName(f))
		if only != "" && volumeDisplayName(f) != only && f.Name != only {
			continue
		}
		matched = true
		if !f.Chunked() {
			// Blob form: a single .tar.gz file, no chunk
			// index, no positioned reads. v1 refuses it
			// explicitly instead of failing obscurely.
			return nil, &UnsupportedVolumeError{
				Volume: f.Name,
				Reason: "整流 gzip 存储无随机访问索引（本地/blob 模式），v1 不支持挂载",
			}
		}
		stream, err := NewChunkStream(store, cache, f.Chunks, m)
		if err != nil {
			return nil, fmt.Errorf("卷 %s 块序列无效: %v", f.Name, err)
		}
		payloadFP := "cas:" + f.SHA256
		scPath := sidecarPath(snapDir, f.Name)
		idx, err := loadSidecar(scPath, "sys", rs.Set, rs.Snapshot, f.Name, payloadFP, f.SizeBytes, manSHA)
		if err != nil {
			// A stale or corrupt sidecar is not fatal: the
			// catalog fast path below rebuilds it. Only a
			// catalog failure is fatal (explicit prepare).
			logf("挂载索引 %s 不可用（%v），改走目录索引重建", f.Name, err)
			idx = nil
		}
		if idx == nil {
			catPath := ""
			if snapDir != "" {
				catPath = filepath.Join(snapDir, "catalog", f.Name+".json")
			}
			if catPath == "" {
				return nil, &PrepareRequiredError{Volume: f.Name, Reason: "无快照目录、无目录索引"}
			}
			rawCat, err := os.ReadFile(catPath)
			if err != nil {
				return nil, &PrepareRequiredError{Volume: f.Name, Reason: "无目录索引文件"}
			}
			var cat backup.Catalog
			if err := json.Unmarshal(rawCat, &cat); err != nil {
				return nil, &PrepareRequiredError{Volume: f.Name, Reason: fmt.Sprintf("目录索引无法解析: %v", err)}
			}
			idx, _, err = buildFromCatalog(&cat, stream, "sys", rs.Set, rs.Snapshot, f.Name, payloadFP, f.SizeBytes, manSHA)
			if err != nil {
				return nil, &PrepareRequiredError{Volume: f.Name, Reason: fmt.Sprintf("目录索引不可靠: %v", err)}
			}
			if err := writeSidecar(scPath, idx); err != nil {
				logf("写挂载索引缓存失败（不影响本次挂载）: %v", err)
			}
		}
		vols = append(vols, &Volume{
			Display: volumeDisplayName(f), Payload: f.Name,
			Index: idx, Stream: stream,
		})
	}
	if only != "" && !matched {
		return nil, fmt.Errorf("卷 %q 不存在，可用卷：%s", only, strings.Join(names, "、"))
	}
	return vols, nil
}

// PrepareSysVolume builds one volume's index by full scan
// and writes the sidecar. It is the explicit index-preparation
// path: slow for huge volumes, but complete and trustworthy.
func PrepareSysVolume(data string, rs *ResolvedSet, payload string, store *ChunkStore, cache *BlockCache, m *Metrics) (*MountIndex, error) {
	raw, parsed, err := readSnapshotManifest(data, "sys", rs.Set, rs.Snapshot)
	if err != nil {
		return nil, fmt.Errorf("读快照清单失败: %v", err)
	}
	man, ok := parsed.(*backup.Manifest)
	if !ok {
		return nil, fmt.Errorf("快照清单类型错误")
	}
	manSHA := manifestSHA(raw)
	snapDir := snapshotDir(data, "sys", rs.Set, rs.Snapshot)
	for i := range man.Files {
		f := man.Files[i]
		if f.Name != payload {
			continue
		}
		if !f.Chunked() {
			return nil, &UnsupportedVolumeError{
				Volume: f.Name,
				Reason: "整流 gzip 存储无随机访问索引（本地/blob 模式），v1 不支持挂载",
			}
		}
		stream, err := NewChunkStream(store, cache, f.Chunks, m)
		if err != nil {
			return nil, fmt.Errorf("卷 %s 块序列无效: %v", f.Name, err)
		}
		idx, skipped, err := buildFromScan(stream, "sys", rs.Set, rs.Snapshot, f.Name, "cas:"+f.SHA256, f.SizeBytes, manSHA)
		if err != nil {
			return nil, err
		}
		if skipped > 0 {
			fmt.Printf("警告：卷 %s 有 %d 个未知类型条目未挂入\n", f.Name, skipped)
		}
		scPath := sidecarPath(snapDir, f.Name)
		if err := writeSidecar(scPath, idx); err != nil {
			return nil, fmt.Errorf("写挂载索引失败: %v", err)
		}
		return idx, nil
	}
	return nil, fmt.Errorf("快照中没有卷 %q", payload)
}

// PreparedVolume is one volume's prepare outcome.
type PreparedVolume struct {
	Display string // mount subdir name (lv-<lv>, boot, esp)
	Entries int    // index entries built
	Sidecar string // sidecar path written ("" for legacy snapshots: built, not persisted)
}

// PrepareSysVolumes builds indexes by full scan for a
// snapshot's volumes (or one --volume). Blob volumes are
// skipped with a warning in the result (prepare is a batch
// maintenance pass; mount, by contrast, refuses a set with
// an unmountable volume outright). The returned list covers
// only volumes actually prepared.
func PrepareSysVolumes(data string, rs *ResolvedSet, volume string, store *ChunkStore, cache *BlockCache, m *Metrics) ([]PreparedVolume, error) {
	raw, parsed, err := readSnapshotManifest(data, "sys", rs.Set, rs.Snapshot)
	if err != nil {
		return nil, fmt.Errorf("读快照清单失败: %v", err)
	}
	man, ok := parsed.(*backup.Manifest)
	if !ok {
		return nil, fmt.Errorf("快照清单类型错误")
	}
	manSHA := manifestSHA(raw)
	snapDir := snapshotDir(data, "sys", rs.Set, rs.Snapshot)
	var out []PreparedVolume
	for i := range man.Files {
		f := man.Files[i]
		if volume != "" && volumeDisplayName(f) != volume && f.Name != volume {
			continue
		}
		if !f.Chunked() {
			fmt.Printf("跳过卷 %s：整流 gzip 存储无随机访问索引，v1 不支持挂载\n", f.Name)
			continue
		}
		stream, err := NewChunkStream(store, cache, f.Chunks, m)
		if err != nil {
			return nil, fmt.Errorf("卷 %s 块序列无效: %v", f.Name, err)
		}
		idx, skipped, err := buildFromScan(stream, "sys", rs.Set, rs.Snapshot, f.Name, "cas:"+f.SHA256, f.SizeBytes, manSHA)
		if err != nil {
			return nil, fmt.Errorf("卷 %s 扫描失败: %v", f.Name, err)
		}
		if skipped > 0 {
			fmt.Printf("警告：卷 %s 有 %d 个未知类型条目未挂入\n", f.Name, skipped)
		}
		scPath := sidecarPath(snapDir, f.Name)
		if err := writeSidecar(scPath, idx); err != nil {
			return nil, fmt.Errorf("卷 %s 写挂载索引失败: %v", f.Name, err)
		}
		out = append(out, PreparedVolume{Display: volumeDisplayName(f), Entries: len(idx.Entries), Sidecar: scPath})
	}
	if volume != "" && len(out) == 0 {
		return nil, fmt.Errorf("快照中没有卷 %q", volume)
	}
	return out, nil
}

// LoadFsIndex loads a file set's index directly from its
// manifest: FileEntry already carries every attribute, so no
// tar parsing and no sidecar are involved.
func LoadFsIndex(data string, rs *ResolvedSet) (*MountIndex, *backup.FilesetManifest, error) {
	raw, parsed, err := readSnapshotManifest(data, "fs", rs.Set, rs.Snapshot)
	if err != nil {
		return nil, nil, fmt.Errorf("读快照清单失败: %v", err)
	}
	man, ok := parsed.(*backup.FilesetManifest)
	if !ok {
		return nil, nil, fmt.Errorf("快照清单类型错误")
	}
	// Keep the resolved snapshot ID on the manifest for the
	// index binding (manifests read via the legacy fallback
	// may carry an older stamped ID).
	man.Snapshot = rs.Snapshot
	return buildFromFileEntries(man, manifestSHA(raw)), man, nil
}

// MatchVolume selects one volume by display name or payload
// file name for --volume single-volume mounts.
func MatchVolume(vols []*Volume, want string) (*Volume, error) {
	for _, v := range vols {
		if v.Display == want || v.Payload == want {
			return v, nil
		}
	}
	var names []string
	for _, v := range vols {
		names = append(names, v.Display)
	}
	return nil, fmt.Errorf("卷 %q 不存在，可用卷：%s", want, strings.Join(names, "、"))
}
