package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"modavd/internal/components"
	"modavd/internal/errs"
)

const (
	maxKSUImportFiles = 8
	maxKSUImportPart  = 64 << 20
	maxKSUImportBody  = 256 << 20
	maxKSUModuleFiles = 16
	maxKSUModulePart  = 256 << 20
	maxKSUModuleBody  = 512 << 20
)

func (s *server) handleKernelSU(action string) http.HandlerFunc {
	kind, doing, done := kindKernelSUInstall, "正在启用 KernelSU（会冷启动两次以激活模块系统）", "已启用 KernelSU"
	if action == "uninstall" {
		kind, doing, done = kindKernelSUUninstall, "正在移除 KernelSU", "已移除 KernelSU"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		i, ok := pathIndex(w, r)
		if !ok {
			return
		}
		var req struct {
			Purge bool `json:"purge"`
		}
		if !decode(w, r, &req) {
			return
		}
		if req.Purge && action != "uninstall" {
			writeError(w, errs.New(errs.Usage, "purge 只用于移除 KernelSU"))
			return
		}
		if err := s.checkFree(kind, i); err != nil {
			writeError(w, err)
			return
		}
		if err := s.mgr.KernelSUCheck(i, action); err != nil {
			writeError(w, err)
			return
		}
		purge := req.Purge
		s.respondJob(w)(s.startJob(kind, i, func(ctx context.Context, j *job, b backend) (any, error) {
			s.setProgress(j, jobProgress{Step: kind, Message: fmt.Sprintf("实例 %d %s", i, doing), Total: progressTotal})
			res, err := b.KernelSU(ctx, i, action, purge)
			if err != nil {
				return nil, err
			}
			s.setProgress(j, jobProgress{Step: "done", Message: fmt.Sprintf("实例 %d %s", i, done), Done: progressTotal, Total: progressTotal})
			return res, nil
		}))
	}
}

func (s *server) handleKernelSUModules(w http.ResponseWriter, r *http.Request) {
	i, ok := pathIndex(w, r)
	if !ok {
		return
	}
	if in, ok := s.hub.cachedInstance(i, statusMaxAge); ok && !in.Booted {
		writeError(w, errs.Newf(errs.Busy, "实例 %d 没有开机", i).WithAdvice("开机后才能查看已安装的 KernelSU 模块"))
		return
	}
	if err := s.instanceBusy(i); err != nil {
		writeError(w, err)
		return
	}
	mods, err := s.mgr.KernelSUModules(r.Context(), i)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"index": i, "modules": mods})
}

func (s *server) handleFetchKernelSU(w http.ResponseWriter, r *http.Request) {
	if err := s.checkFree(kindKernelSUImport, rootJobIndex); err != nil {
		writeError(w, err)
		return
	}
	s.respondJob(w)(s.startRootJob(kindKernelSUImport, func(ctx context.Context, j *job, _ backend) (any, error) {
		return s.jobDiag(j).FetchKernelSU(ctx, func(p DiagProgress) { s.setDiagProgress(j, p) })
	}))
}

func (s *server) handleImportKernelSU(w http.ResponseWriter, r *http.Request) {
	if err := s.checkFree(kindKernelSUImport, rootJobIndex); err != nil {
		writeError(w, err)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "multipart/form-data" {
		writeError(w, errs.New(errs.Usage, "导入要用 multipart/form-data 上传，文件字段名 file（每个文件一个）"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxKSUImportBody)
	dir, files, err := receiveBoundedImport(r, maxKSUImportFiles, maxKSUImportPart)
	if err != nil {
		writeError(w, err)
		return
	}
	v, err := s.startRootJob(kindKernelSUImport, func(ctx context.Context, j *job, _ backend) (any, error) {
		defer os.RemoveAll(dir)
		return s.jobDiag(j).ImportKernelSU(ctx, files, func(p DiagProgress) { s.setDiagProgress(j, p) })
	})
	if err != nil {
		os.RemoveAll(dir)
	}
	s.respondJob(w)(v, err)
}

func (s *server) handleKernelSUModuleInstall(w http.ResponseWriter, r *http.Request) {
	i, ok := pathIndex(w, r)
	if !ok {
		return
	}
	if err := s.checkFree(kindKernelSUModuleInstall, i); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.KernelSUCheck(i, "module-install"); err != nil {
		writeError(w, err)
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "multipart/form-data" {
		writeError(w, errs.New(errs.Usage, "导入模块要用 multipart/form-data 上传，文件字段名 file（每个 .zip 一个）"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxKSUModuleBody)
	dir, files, err := receiveBoundedImport(r, maxKSUModuleFiles, maxKSUModulePart)
	if err != nil {
		writeError(w, err)
		return
	}
	paths := make([]string, len(files))
	for k, f := range files {
		paths[k] = f.Path
	}
	v, err := s.startJob(kindKernelSUModuleInstall, i, func(ctx context.Context, j *job, b backend) (any, error) {
		defer os.RemoveAll(dir)
		s.setProgress(j, jobProgress{Step: kindKernelSUModuleInstall, Message: fmt.Sprintf("实例 %d 正在刷入 %d 个 KernelSU 模块（会冷启动一次）", i, len(paths)), Total: progressTotal})
		res, err := b.KernelSUInstallModules(ctx, i, paths, true)
		if err != nil {
			return nil, err
		}
		s.setProgress(j, jobProgress{Step: "done", Message: fmt.Sprintf("实例 %d 已导入 KernelSU 模块", i), Done: progressTotal, Total: progressTotal})
		return res, nil
	})
	if err != nil {
		os.RemoveAll(dir)
	}
	s.respondJob(w)(v, err)
}

func (s *server) handleKernelSUModuleRemove(w http.ResponseWriter, r *http.Request) {
	i, ok := pathIndex(w, r)
	if !ok {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.ID == "" {
		writeError(w, errs.New(errs.Usage, "缺少要卸载的模块 ID"))
		return
	}
	if err := s.checkFree(kindKernelSUModuleRemove, i); err != nil {
		writeError(w, err)
		return
	}
	if err := s.mgr.KernelSUCheck(i, "module-remove"); err != nil {
		writeError(w, err)
		return
	}
	id := req.ID
	s.respondJob(w)(s.startJob(kindKernelSUModuleRemove, i, func(ctx context.Context, j *job, b backend) (any, error) {
		s.setProgress(j, jobProgress{Step: kindKernelSUModuleRemove, Message: fmt.Sprintf("实例 %d 正在移除模块 %s（会冷启动一次）", i, id), Total: progressTotal})
		res, err := b.KernelSURemoveModule(ctx, i, id, true)
		if err != nil {
			return nil, err
		}
		s.setProgress(j, jobProgress{Step: "done", Message: fmt.Sprintf("实例 %d 已移除模块 %s", i, id), Done: progressTotal, Total: progressTotal})
		return res, nil
	}))
}

func receiveBoundedImport(r *http.Request, maxFiles int, maxPart int64) (dir string, files []components.ImportFile, err error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", nil, errs.Wrap(errs.Usage, err, "上传的内容不是有效的 multipart/form-data")
	}
	defer func() {
		if err != nil && dir != "" {
			os.RemoveAll(dir)
			dir, files = "", nil
		}
	}()
	for {
		part, perr := mr.NextPart()
		if errors.Is(perr, io.EOF) {
			break
		}
		if perr != nil {
			return dir, nil, errs.Wrap(errs.Usage, perr, "上传没有传完: "+perr.Error())
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		if len(files) == maxFiles {
			part.Close()
			return dir, nil, errs.Newf(errs.InvalidArgument, "一次最多上传 %d 个文件", maxFiles)
		}
		name := safeFileName(part.FileName())
		if part.FileName() == "" {
			name = fmt.Sprintf("文件 %d", len(files)+1)
		}
		if dir == "" {
			if err := os.MkdirAll(uploadRoot(), 0o755); err != nil {
				return "", nil, errs.Wrap(errs.Internal, err, "建不了临时文件夹 "+uploadRoot()+": "+err.Error())
			}
			if dir, err = os.MkdirTemp(uploadRoot(), "upload-"); err != nil {
				return "", nil, errs.Wrap(errs.Internal, err, "建不了临时文件夹: "+err.Error())
			}
		}
		path := filepath.Join(dir, fmt.Sprintf("%d-%s", len(files)+1, name))
		n, err := saveImportPart(path, io.LimitReader(part, maxPart+1))
		if err != nil {
			return dir, nil, err
		}
		if n > maxPart {
			return dir, nil, errs.Newf(errs.InvalidArgument, "%s 超过单个文件大小上限", name)
		}
		if n == 0 {
			return dir, nil, errs.Newf(errs.InvalidArgument, "上传的 %s 是空文件", name)
		}
		files = append(files, components.ImportFile{Path: path, Name: name})
	}
	if len(files) == 0 {
		return dir, nil, errs.New(errs.Usage, "上传里没有文件字段 file")
	}
	return dir, files, nil
}
