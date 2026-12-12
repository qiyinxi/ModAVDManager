package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"modavd/internal/appproxy"
	"modavd/internal/jsonord"
	"modavd/internal/root"
)

func (opt CollectOptions) includes(index int) bool {
	return opt.Instances == nil || slices.Contains(opt.Instances, index)
}

func (opt CollectOptions) includesName(name string) bool {
	if opt.Instances == nil {
		return true
	}
	i, ok := diagnosticIndex(name)
	return ok && opt.includes(i)
}

func (opt CollectOptions) selectionSummary(available []int) []string {
	if opt.Instances == nil {
		return nil
	}
	var omitted []int
	for _, i := range available {
		if !opt.includes(i) {
			omitted = append(omitted, i)
		}
	}
	names := func(indices []int) string {
		indices = slices.Clone(indices)
		slices.Sort(indices)
		var out []string
		for _, i := range slices.Compact(indices) {
			out = append(out, root.AvdName(i))
		}
		if len(out) == 0 {
			return "无"
		}
		return strings.Join(out, "、")
	}
	return []string{"已选实例：" + names(opt.Instances), "未选实例：" + names(omitted)}
}

// dropProxyPackages removes instances.<i>.appProxyPackages (the apps installed in the guest) from mas-avd.json. Keys
// are matched on their decoded text and without regard to case, the way encoding/json reads the file back.
func dropProxyPackages(v *jsonord.Value) {
	for _, key := range v.Obj().Keys() {
		if !strings.EqualFold(key, "instances") {
			continue
		}
		instances := v.Obj().Get(key).Obj()
		for _, k := range instances.Keys() {
			inst := instances.Get(k).Obj()
			for _, name := range inst.Keys() {
				if strings.EqualFold(name, appproxy.PackagesMetaKey) {
					inst.Delete(name)
				}
			}
		}
	}
}

// hasProxyPackages reports whether an app list key is anywhere in v, at any depth.
func hasProxyPackages(v *jsonord.Value) bool {
	switch v.Kind() {
	case jsonord.Object:
		for _, key := range v.Obj().Keys() {
			if strings.EqualFold(key, appproxy.PackagesMetaKey) || hasProxyPackages(v.Obj().Get(key)) {
				return true
			}
		}
	case jsonord.Array:
		for _, item := range v.Items() {
			if hasProxyPackages(item) {
				return true
			}
		}
	}
	return false
}

// errMetadataWithheld: mas-avd.json does not parse, or still has app lists after dropProxyPackages (they are
// somewhere it does not look), so the report goes without it.
var errMetadataWithheld = errors.New("mas-avd.json could not be cleaned of app lists")

// copyMetadata copies mas-avd.json into a full report without the app lists. The file is read and cleaned outside
// the report's staging folder, and only the clean copy is written to dst. Nothing is decided on the raw text, where
// one key can be spelled several ways: the file is parsed, the app lists are taken out of the parsed tree, and the
// copy is written from that tree. When the file does not parse, or the tree still has an app list, nothing is
// written and errMetadataWithheld is returned.
func copyMetadata(src, dst string) error {
	tmp, err := os.CreateTemp("", "modavd-meta-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if _, err := copyShared(src, tmpPath, 0); err != nil {
		return err
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}
	v, err := jsonord.Parse(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if err != nil || v.Kind() != jsonord.Object {
		return errMetadataWithheld
	}
	dropProxyPackages(v)
	if hasProxyPackages(v) {
		return errMetadataWithheld
	}
	return os.WriteFile(dst, v.MarshalPython(), 0600)
}

func (opt CollectOptions) metadata(r *root.Root) (*jsonord.Value, error) {
	v, err := r.ReadMetadata()
	if err != nil || opt.Instances == nil {
		return v, err
	}
	dropProxyPackages(v)
	for _, key := range v.Obj().Keys() {
		if !strings.EqualFold(key, "instances") {
			continue
		}
		instances := v.Obj().Get(key).Obj()
		if instances == nil {
			v.Obj().Delete(key)
			continue
		}
		for _, k := range instances.Keys() {
			if !opt.includesName(root.AvdNamePrefix + k) {
				instances.Delete(k)
			}
		}
	}
	return v, nil
}

var bootWatchOwner = regexp.MustCompile(`^实例 ([0-9]+)\b`)

// The watch writes messages for several instances into the same JSON-lines file.
// A rotated or partial record with no recognizable owner stays out of a scoped report.
func (c *collector) copyBootWatch(src, dst string) error {
	in, err := root.OpenShared(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.NewSectionReader(in, max(0, info.Size()-managerLogTailBytes), managerLogTailBytes))
	if err != nil {
		return err
	}
	var out bytes.Buffer
	for line := range bytes.Lines(data) {
		var msg struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		m := bootWatchOwner.FindStringSubmatch(msg.Msg)
		if m != nil && c.opt.includesName(root.AvdNamePrefix+m[1]) {
			out.Write(line)
		}
	}
	if out.Len() == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.WriteFile(dst, out.Bytes(), 0600)
}

var hostSampleName = regexp.MustCompile(`^host-samples-(current|interrupted|incident-[0-9]+)\.json$`)

// Host metrics apply to the whole machine. Filter events in the bounded snapshot
// before the host sampler projects its shareable schema and summarizes it.
func (opt CollectOptions) copyHostSample(dst io.Writer, snapshot *io.LimitedReader) (int64, error) {
	limit := snapshot.N
	data, err := io.ReadAll(snapshot)
	if err != nil {
		return 0, err
	}
	var window map[string]json.RawMessage
	if err := json.Unmarshal(data, &window); err != nil {
		return 0, err
	}
	for key, raw := range window {
		if !strings.EqualFold(key, "events") {
			continue
		}
		var events []json.RawMessage
		if err := json.Unmarshal(raw, &events); err != nil {
			return 0, err
		}
		kept := events[:0]
		for _, event := range events {
			var owner struct {
				Instance *int `json:"instance"`
			}
			if json.Unmarshal(event, &owner) == nil && owner.Instance != nil && opt.includes(*owner.Instance) {
				kept = append(kept, event)
			}
		}
		if len(kept) == 0 {
			delete(window, key)
			continue
		}
		window[key], err = json.Marshal(kept)
		if err != nil {
			return 0, err
		}
	}
	data, err = json.Marshal(window)
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > limit {
		return 0, io.ErrShortBuffer
	}
	n, err := dst.Write(data)
	return int64(n), err
}
