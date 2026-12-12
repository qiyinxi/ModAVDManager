package keymap

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"modavd/internal/avd"
	"modavd/internal/errs"
	"modavd/internal/root"
)

const FileName = "modavd-keymap.json"

func Path(r *root.Root, index int) string {
	return filepath.Join(avd.Dir(r, index), FileName)
}

func Load(r *root.Root, index int) (Document, error) {
	if _, err := avd.Get(r, index); err != nil {
		return Document{}, err
	}
	return read(Path(r, index))
}

func read(path string) (Document, error) {
	f, err := root.OpenShared(path)
	if errors.Is(err, fs.ErrNotExist) {
		return emptyDocument(), nil
	}
	if err != nil {
		return Document{}, errs.Wrap(errs.Internal, err, "读不了实例的按键映射文件")
	}
	defer f.Close()
	return DecodeDocument(f)
}

func Save(ctx context.Context, r *root.Root, index int, expected int64, next Document) (Document, error) {
	if next.Revision != expected {
		return Document{}, invalid("revision", "草稿版本必须与预期版本一致")
	}
	next.ReplacementBackup = nil
	return update(ctx, r, index, expected, func(doc *Document) error {
		*doc = next
		return nil
	})
}

func Import(ctx context.Context, r *root.Root, index int, expected int64, exchange Exchange) (Document, error) {
	return update(ctx, r, index, expected, func(doc *Document) error {
		if len(doc.Profiles)+len(exchange.Profiles) > maxProfiles {
			return invalid("profiles", "导入后最多可保留 128 套方案")
		}
		doc.ReplacementBackup = nil
		for _, imported := range exchange.Profiles {
			profile := withFreshBindings(imported)
			profile.ID = rand.Text()
			profile.Name = availableName(doc.Profiles, profile.Name)
			doc.Profiles = append(doc.Profiles, profile)
		}
		return nil
	})
}

func Replace(ctx context.Context, r *root.Root, index int, expected int64, profileID string, exchange Exchange) (Document, error) {
	if len(exchange.Profiles) != 1 {
		return Document{}, invalid("profiles", "替换时需要一套方案")
	}
	return update(ctx, r, index, expected, func(doc *Document) error {
		i := findProfile(doc.Profiles, profileID)
		if i < 0 {
			return errs.New(errs.NotFound, "要替换的方案不存在")
		}
		next := withFreshBindings(exchange.Profiles[0])
		next.ID = profileID
		others := slices.Delete(slices.Clone(doc.Profiles), i, i+1)
		next.Name = availableName(others, next.Name)
		doc.ReplacementBackup = &ReplacementBackup{
			Profile: doc.Profiles[i], ReplacedRevision: doc.Revision + 1, Enabled: new(doc.Enabled),
		}
		doc.Profiles[i] = next
		if doc.ActiveProfileID == profileID {
			doc.Enabled = false
		}
		return nil
	})
}

func UndoReplacement(ctx context.Context, r *root.Root, index int, expected int64) (Document, error) {
	return update(ctx, r, index, expected, func(doc *Document) error {
		if doc.ReplacementBackup == nil {
			return errs.New(errs.NotFound, "没有可以撤销的方案替换")
		}
		backup := doc.ReplacementBackup
		profile := backup.Profile
		i := findProfile(doc.Profiles, profile.ID)
		doc.Profiles[i] = profile
		if backup.Enabled != nil {
			doc.Enabled = *backup.Enabled
		}
		doc.ReplacementBackup = nil
		return nil
	})
}

func findProfile(profiles []Profile, id string) int {
	return slices.IndexFunc(profiles, func(p Profile) bool { return p.ID == id })
}

func withFreshBindings(p Profile) Profile {
	p.Bindings = slices.Clone(p.Bindings)
	for i := range p.Bindings {
		p.Bindings[i].ID = rand.Text()
	}
	return p
}

func Export(doc Document, profileID string) (Exchange, error) {
	profiles := doc.Profiles
	if profileID != "" {
		i := findProfile(profiles, profileID)
		if i < 0 {
			return Exchange{}, errs.New(errs.NotFound, "要导出的方案不存在")
		}
		profiles = profiles[i : i+1]
	}
	if len(profiles) == 0 {
		return Exchange{}, errs.New(errs.NotFound, "没有可以导出的按键方案")
	}
	return Exchange{Format: ExchangeFormat, SchemaVersion: SchemaVersion, Profiles: profiles}, nil
}

func availableName(profiles []Profile, name string) string {
	contains := func(candidate string) bool {
		return slices.ContainsFunc(profiles, func(p Profile) bool { return strings.EqualFold(p.Name, candidate) })
	}
	if !contains(name) {
		return name
	}
	runes := []rune(name)
	for n := 2; ; n++ {
		suffix := " (" + strconv.Itoa(n) + ")"
		candidate := string(runes[:min(len(runes), maxName-len(suffix))]) + suffix
		if !contains(candidate) {
			return candidate
		}
	}
}

func update(ctx context.Context, r *root.Root, index int, expected int64, change func(*Document) error) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	lock, err := r.LockInstanceConfig(index)
	if err != nil {
		return Document{}, err
	}
	defer lock.Unlock()
	doc, err := Load(r, index)
	if err != nil {
		return Document{}, err
	}
	if expected != doc.Revision {
		return Document{}, errs.WithDetails(errs.Newf(errs.Busy, "按键映射已更新（当前版本 %d，草稿版本 %d）", doc.Revision, expected).
			WithAdvice("重新加载最新方案，再应用草稿修改"), map[string]string{
			errs.Reason: "revision_conflict", "current_revision": strconv.FormatInt(doc.Revision, 10),
		})
	}
	if doc.Revision == MaxRevision {
		return Document{}, invalid("revision", "版本号超出范围")
	}
	if err := change(&doc); err != nil {
		return Document{}, err
	}
	doc.Revision = expected + 1
	if err := doc.validate(); err != nil {
		return Document{}, err
	}
	if err := write(ctx, Path(r, index), doc); err != nil {
		return Document{}, errs.Wrap(errs.Internal, err, "保存实例的按键映射失败")
	}
	return doc, nil
}

func write(ctx context.Context, path string, doc Document) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	blob, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	blob = append(blob, '\n')
	if len(blob) > MaxBytes {
		return fmt.Errorf("serialized keymap exceeds the size limit")
	}

	// The file is in the target directory so the rename commits on one volume.
	temp, err := os.CreateTemp(filepath.Dir(path), FileName+".modavd-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(blob)
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.ReplaceWithRetryContext(ctx, temp.Name(), path)
}
