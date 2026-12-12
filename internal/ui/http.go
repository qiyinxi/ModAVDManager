package ui

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"modavd/internal/errs"
	"modavd/internal/root"
	"modavd/internal/usage"
)

// maxJSONBody: every JSON request body is a handful of fields.
const maxJSONBody = 64 << 10

func (s *server) routes() {
	m := http.NewServeMux()
	m.HandleFunc("/", s.handleStatic)
	m.HandleFunc("/api/", s.handleNoAPI)
	m.HandleFunc("GET /api/info", s.handleInfo)
	m.HandleFunc("GET /api/usage", s.handleUsage)
	m.HandleFunc("GET /api/locale", s.handleLocale)
	m.HandleFunc("PUT /api/locale", s.handleSetLocale)
	m.HandleFunc("GET /api/theme", s.handleTheme)
	m.HandleFunc("PUT /api/theme", s.handleSetTheme)
	m.HandleFunc("GET /api/instances", s.handleList)
	m.HandleFunc("POST /api/instances", s.handleCreate)
	m.HandleFunc("GET /api/instances/{i}", s.handleGet)
	m.HandleFunc("PATCH /api/instances/{i}", s.handleUpdate)
	m.HandleFunc("GET /api/instances/{i}/diagnostics/preview", s.handleDiagnosticsPreview)
	m.HandleFunc("DELETE /api/instances/{i}", s.handleDelete)
	m.HandleFunc("POST /api/instances/{i}/start", s.handleStart)
	m.HandleFunc("POST /api/instances/{i}/stop", s.handleStop)
	m.HandleFunc("GET /api/game-sources", s.handleGameList)
	m.HandleFunc("POST /api/game-sources/browse", s.handleGameBrowse)
	m.HandleFunc("POST /api/instances/{i}/import-game", s.handleGameImport)
	m.HandleFunc("POST /api/instances/{i}/install", s.handleInstall)
	m.HandleFunc("POST /api/instances/{i}/disk-compact", s.handleDiskCompact)
	m.HandleFunc("POST /api/instances/{i}/resume", s.handleResumeCreate)
	m.HandleFunc("POST /api/instances/{i}/clone", s.handleClone)
	m.HandleFunc("POST /api/instances/{i}/playstore-install", s.handlePlayStore("install"))
	m.HandleFunc("POST /api/instances/{i}/playstore-uninstall", s.handlePlayStore("uninstall"))
	m.HandleFunc("GET /api/instances/{i}/playstore-gsfid", s.handlePlayStoreGSFID)
	m.HandleFunc("POST /api/instances/{i}/ksu-install", s.handleKernelSU("install"))
	m.HandleFunc("POST /api/instances/{i}/ksu-uninstall", s.handleKernelSU("uninstall"))
	m.HandleFunc("GET /api/instances/{i}/ksu-modules", s.handleKernelSUModules)
	m.HandleFunc("POST /api/instances/{i}/ksu-modules/install", s.handleKernelSUModuleInstall)
	m.HandleFunc("POST /api/instances/{i}/ksu-modules/remove", s.handleKernelSUModuleRemove)
	m.HandleFunc("POST /api/instances/{i}/gles32-on", s.handleGLES32("on"))
	m.HandleFunc("POST /api/instances/{i}/gles32-off", s.handleGLES32("off"))
	m.HandleFunc("POST /api/instances/{i}/input", s.handleInput)
	m.HandleFunc("GET /api/instances/{i}/screenshot", s.handleScreenshot)
	m.HandleFunc("GET /api/instances/{i}/log", s.handleLog)
	m.HandleFunc("GET /api/instances/{i}/proxy", s.handleProxyGet)
	m.HandleFunc("GET /api/instances/{i}/keymap", s.handleKeymapGet)
	m.HandleFunc("PUT /api/instances/{i}/keymap", s.handleKeymapWrite)
	m.HandleFunc("POST /api/instances/{i}/keymap/import", s.handleKeymapWrite)
	m.HandleFunc("GET /api/instances/{i}/keymap/export", s.handleKeymapExport)
	m.HandleFunc("POST /api/keymap/draft-export", s.handleKeymapDraftExport)
	m.HandleFunc("POST /api/keymap/vendor-preview", s.handleKeymapVendorPreview)
	m.HandleFunc("GET /api/keymap/vendor-sources", s.handleKeymapVendorSources)
	m.HandleFunc("PUT /api/instances/{i}/proxy", s.handleProxyPut)
	m.HandleFunc("GET /api/instances/{i}/packages", s.handleProxyPackages)
	m.HandleFunc("GET /api/proxy/suggest", s.handleProxySuggest)
	m.HandleFunc("POST /api/proxy/probe", s.handleProxyProbe)
	m.HandleFunc("POST /api/open", s.handleOpen)
	m.HandleFunc("POST /api/window", s.handleWindow)
	m.HandleFunc("GET /api/components", s.handleComponents)
	m.HandleFunc("GET /api/components/license", s.handleComponentLicense)
	m.HandleFunc("GET /api/components/source", s.handleComponentSource)
	m.HandleFunc("PUT /api/components/source", s.handleComponentSource)
	m.HandleFunc("POST /api/components/fetch", s.handleComponentsFetch)
	m.HandleFunc("POST /api/components/import-playstore", s.handleImportPlayStore)
	m.HandleFunc("POST /api/components/import-ksu", s.handleImportKernelSU)
	m.HandleFunc("POST /api/components/fetch-ksu", s.handleFetchKernelSU)
	m.HandleFunc("GET /api/diag/recent-instances", s.handleRecentInstances)
	m.HandleFunc("POST /api/diag/collect", s.handleDiagCollect)
	m.HandleFunc("GET /api/diag/report-config", s.handleReportConfig)
	m.HandleFunc("GET /api/boss-keys", s.handleBossKeys)
	m.HandleFunc("POST /api/boss-keys/check", s.handleBossKeyCheck)
	m.HandleFunc("GET /api/check", s.handleCheck)
	m.HandleFunc("GET /api/jobs", s.handleJobs)
	m.HandleFunc("GET /api/jobs/{id}", s.handleJob)
	m.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancel)
	m.HandleFunc("GET /api/events", s.handleEvents)
	m.HandleFunc("GET /api/update", s.handleUpdateGet)
	m.HandleFunc("POST /api/update/check", s.handleUpdateCheck)
	m.HandleFunc("POST /api/update/settings", s.handleUpdateSettings)
	m.HandleFunc("POST /api/update/apply", s.handleUpdateApply)
	m.HandleFunc("POST /api/update/handoff/take", s.handleUpdateHandoffTake)
	m.HandleFunc("POST /api/update/handoff/receive", s.handleUpdateHandoffReceive)
	s.mux = m
}

func (s *server) handleUsage(w http.ResponseWriter, r *http.Request) {
	result, err := usage.Scan(r.Context(), s.root)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleWindow restores the existing manager window, or opens one when the
// command line is asking an already-running manager to show itself.
func (s *server) handleWindow(w http.ResponseWriter, _ *http.Request) {
	s.toggleMu.Lock()
	defer s.toggleMu.Unlock()
	if s.windowClosing {
		// Exiting (an update hand-off reopens the manager): a window started now would only
		// race the exit, and its page would outlive the server.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	found, err := s.managerWindows(false)
	if err != nil {
		writeError(w, err)
		return
	}
	if found {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if _, err := s.openManagerWindow(s.base + "?t=" + s.token); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ServeHTTP applies the checks every request goes through, then routes.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if !s.hostOK(r.Host) {
		writeErrorStatus(w, http.StatusForbidden, "forbidden", "请求的 Host 不是本机管理器的地址", "")
		return
	}
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Cache-Control", "no-store")
		if !s.authed(r) {
			writeErrorStatus(w, http.StatusUnauthorized, "unauthorized", "没有登录管理器",
				"请关掉这个页面，重新打开 ModAVD")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.originOK(r.Header.Get("Origin")) {
			writeErrorStatus(w, http.StatusForbidden, "forbidden", "请求不是从管理器页面发出的", "")
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

// cookieName carries our port because cookies are per host and multiple managers can share a default browser.
func (s *server) cookieName() string { return cookieBase + "_" + strconv.Itoa(s.port) }

func (s *server) authed(r *http.Request) bool {
	for _, c := range r.CookiesNamed(s.cookieName()) {
		if subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.token)) == 1 {
			return true
		}
	}
	return false
}

func (s *server) handleNoAPI(w http.ResponseWriter, r *http.Request) {
	writeError(w, errs.Newf(errs.NotFound, "没有这个接口: %s %s", r.Method, r.URL.Path))
}

// ---- responses ---------------------------------------------------------------------------------------------------

type errorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Advice  string            `json:"advice"`
	Details map[string]string `json:"details,omitempty"` // errs.DetailsOf
}

func newErrorBody(err error) *errorBody {
	if err == nil {
		return nil
	}
	e := errs.As(err)
	return &errorBody{Code: e.Code, Message: e.Message, Advice: e.Advice, Details: errs.DetailsOf(e)}
}

// httpStatus is the status table of API.md.
func httpStatus(code string) int {
	switch code {
	case errs.Usage, errs.InvalidArgument:
		return http.StatusBadRequest
	case errs.NotFound:
		return http.StatusNotFound
	case errs.Busy, errs.AlreadyExists, errs.PortConflict:
		return http.StatusConflict
	case errs.NotReady, errs.PrecheckFailed, errs.Unsupported:
		return http.StatusUnprocessableEntity
	case errs.Canceled:
		return 499 // nginx's "client closed request": there is no standard status for it
	case errs.LaunchFailed, errs.InsufficientMemory, errs.UpdateUnavailable, errs.UpdateRejected, errs.ProxyUnavailable:
		return http.StatusBadGateway
	case errs.Timeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		writeErrorStatus(w, http.StatusInternalServerError, errs.Internal, "结果转成 JSON 失败: "+err.Error(), "")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(localizeJSON(buf.Bytes()))
}

func writeError(w http.ResponseWriter, err error) {
	e := newErrorBody(err)
	writeErrorBody(w, httpStatus(e.Code), *e)
}

func writeErrorStatus(w http.ResponseWriter, status int, code, message, advice string) {
	writeErrorBody(w, status, errorBody{Code: code, Message: message, Advice: advice})
}

func writeErrorBody(w http.ResponseWriter, status int, e errorBody) {
	e = localizeError(e)
	body, _ := json.Marshal(struct {
		Error errorBody `json:"error"`
	}{e})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(append(body, '\n'))
}

// ---- requests ----------------------------------------------------------------------------------------------------

// pathIndex reads {i}; on a bad value it writes the 400 and returns false.
func pathIndex(w http.ResponseWriter, r *http.Request) (int, bool) {
	i, err := parseIndex(r.PathValue("i"))
	if err != nil {
		writeError(w, err)
		return 0, false
	}
	return i, true
}

func parseIndex(s string) (int, error) {
	if len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
		if i := int(s[0] - '0'); root.ValidIndex(i) {
			return i, nil
		}
	}
	return 0, errs.Newf(errs.InvalidArgument, "实例编号 %q 不可用（只能是 0–9，5 除外）", s)
}

// decodeJSON reads a JSON request body into v. An empty body leaves v as it is (every field is optional somewhere).
// Unknown fields are refused, so a page that sends a misspelt option hears about it instead of being ignored.
func decodeJSON(r *http.Request, v any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	if err != nil {
		return errs.Wrap(errs.Usage, err, "读请求体失败: "+err.Error())
	}
	if len(data) > maxJSONBody {
		return errs.New(errs.Usage, "请求体太大")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		return errs.New(errs.Usage, "请求体要是 JSON（Content-Type: application/json）")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return jsonError(err)
	}
	if dec.More() {
		return errs.New(errs.Usage, "请求体里只能有一个 JSON 对象")
	}
	return nil
}

func jsonError(err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		field := typeErr.Field
		if field == "" {
			return errs.Wrap(errs.InvalidArgument, err, "请求体要是一个 JSON 对象")
		}
		return errs.Wrap(errs.InvalidArgument, err, fmt.Sprintf("字段 %s 的类型不对（要 %s）", field, jsonKind(typeErr.Type.Kind().String())))
	}
	if msg, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return errs.Wrap(errs.Usage, err, "不认识的字段 "+msg)
	}
	return errs.Wrap(errs.Usage, err, "请求体不是有效的 JSON: "+err.Error())
}

func jsonKind(k string) string {
	switch {
	case strings.HasPrefix(k, "int"), strings.HasPrefix(k, "uint"):
		return "整数"
	case strings.HasPrefix(k, "float"):
		return "数字"
	case k == "bool":
		return "true / false"
	case k == "string":
		return "字符串"
	default:
		return k
	}
}

// decode is decodeJSON writing the 400 itself.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := decodeJSON(r, v); err != nil {
		writeError(w, err)
		return false
	}
	return true
}
