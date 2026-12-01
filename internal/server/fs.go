package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

const maxDirListEntries = 500

type FSPathInfo struct {
	Path        string `json:"path"`
	DisplayPath string `json:"displayPath"`
	Name        string `json:"name"`
	Source      string `json:"source,omitempty"`
	Authorized  bool   `json:"authorized"`
	Exists      bool   `json:"exists"`
	Readable    bool   `json:"readable"`
	Writable    bool   `json:"writable"`
}

type FSContextResponse struct {
	InFnos           bool         `json:"inFnos"`
	OpenAPIAvailable bool         `json:"openApiAvailable"`
	AppName          string       `json:"appName"`
	IsAdmin          bool         `json:"isAdmin"`
	UID              int          `json:"uid"`
	AuthorizedPaths  []FSPathInfo `json:"authorizedPaths"`
	Target           *FSPathInfo  `json:"target,omitempty"`
}

type FSBreadcrumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type FSDirEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type FSListResponse struct {
	Path        string         `json:"path"`
	DisplayPath string         `json:"displayPath"`
	Root        string         `json:"root"`
	Parent      string         `json:"parent,omitempty"`
	Writable    bool           `json:"writable"`
	Truncated   bool           `json:"truncated,omitempty"`
	Breadcrumbs []FSBreadcrumb `json:"breadcrumbs"`
	Entries     []FSDirEntry   `json:"entries"`
}

type fsRootEntry struct {
	path   string
	source string
}

type fsError struct {
	status  int
	message string
}

func (e fsError) Error() string { return e.message }

func handleFSContext(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(response, http.MethodGet, http.MethodHead)
		return
	}
	user := gatewayUserFromRequest(request)
	lang := resolveRequestLanguage(request)
	targetOverride := strings.TrimSpace(request.URL.Query().Get("target"))
	if targetOverride == "" {
		targetOverride = runtime.Config().TargetDirectory
	}
	ctx := runtime.buildFSContext(request.Context(), user, targetOverride, lang)
	writeJSON(response, http.StatusOK, ctx)
}

func handleFSList(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(response, http.MethodGet, http.MethodHead)
		return
	}
	user := gatewayUserFromRequest(request)
	lang := resolveRequestLanguage(request)
	rawPath := strings.TrimSpace(request.URL.Query().Get("path"))
	showHidden := request.URL.Query().Get("showHidden") == "1"
	result, err := runtime.listFSDirectory(request.Context(), user, rawPath, lang, showHidden)
	if err != nil {
		writeFSError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func handleFSMkdir(response http.ResponseWriter, request *http.Request, runtime *Runtime) {
	if request.Method != http.MethodPost {
		methodNotAllowed(response, http.MethodPost)
		return
	}
	if request.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		http.Error(response, "invalid request", http.StatusForbidden)
		return
	}
	var payload struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 8<<10))
	if err := decoder.Decode(&payload); err != nil {
		http.Error(response, "invalid JSON", http.StatusBadRequest)
		return
	}
	user := gatewayUserFromRequest(request)
	lang := resolveRequestLanguage(request)
	created, err := runtime.createFSDirectory(request.Context(), user, payload.Parent, payload.Name, lang)
	if err != nil {
		writeFSError(response, err)
		return
	}
	writeJSON(response, http.StatusCreated, created)
}

func writeFSError(response http.ResponseWriter, err error) {
	var fe fsError
	if errors.As(err, &fe) {
		http.Error(response, fe.message, fe.status)
		return
	}
	http.Error(response, err.Error(), http.StatusInternalServerError)
}

func resolveRequestLanguage(request *http.Request) string {
	if lang := strings.TrimSpace(request.URL.Query().Get("lang")); lang != "" {
		return lang
	}
	if accept := strings.TrimSpace(request.Header.Get("Accept-Language")); accept != "" {
		first := strings.Split(accept, ",")[0]
		first = strings.TrimSpace(strings.Split(first, ";")[0])
		if first != "" {
			return first
		}
	}
	return "zh-CN"
}

func (runtime *Runtime) fnosClient() *fnosOpenAPI {
	if runtime != nil && runtime.fnos != nil {
		return runtime.fnos
	}
	return newFnosOpenAPI("")
}

func (runtime *Runtime) collectFSRoots(ctx context.Context, user GatewayUser) ([]fsRootEntry, bool, bool) {
	client := runtime.fnosClient()
	inFnos := client.inFnos(user)
	openAPI := client.available()
	seen := make(map[string]bool)
	var roots []fsRootEntry
	add := func(raw, source string) {
		cleaned, ok := cleanAbsPath(raw)
		if !ok || seen[cleaned] {
			return
		}
		seen[cleaned] = true
		roots = append(roots, fsRootEntry{path: cleaned, source: source})
	}
	if openAPI {
		if shared, err := client.GetSharedAccessibleFolders(ctx); err == nil {
			for _, p := range shared {
				add(p, "shared")
			}
		}
		if user.UID > 0 {
			if userPaths, err := client.GetUserAccessibleFolders(ctx, user.UID); err == nil {
				for _, p := range userPaths {
					add(p, "user")
				}
			}
		}
	}
	for _, p := range splitEnvPaths(client.getenv("TRIM_DATA_ACCESSIBLE_PATHS")) {
		add(p, "env")
	}
	for _, p := range splitEnvPaths(client.getenv("TRIM_DATA_SHARE_PATHS")) {
		add(p, "share")
	}
	if !inFnos && len(roots) == 0 {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			add(home, "local")
		}
		add("/", "local")
	}
	return roots, inFnos, openAPI
}

func (runtime *Runtime) buildFSContext(ctx context.Context, user GatewayUser, targetRaw, lang string) FSContextResponse {
	client := runtime.fnosClient()
	roots, inFnos, openAPI := runtime.collectFSRoots(ctx, user)

	allPaths := make([]string, 0, len(roots)+1)
	for _, r := range roots {
		allPaths = append(allPaths, r.path)
	}
	targetClean, hasTarget := cleanAbsPath(targetRaw)
	if hasTarget {
		allPaths = append(allPaths, targetClean)
	}

	var displayMap map[string]string
	var aclMap map[string]fnosFileACL
	if openAPI && len(allPaths) > 0 {
		if converted, err := client.ConvertPath(ctx, allPaths, lang); err == nil {
			displayMap = converted
		}
		if user.UID > 0 {
			if checked, err := client.CheckUserACL(ctx, user.UID, allPaths); err == nil {
				aclMap = checked
			}
		}
	}

	authorizedInfos := make([]FSPathInfo, 0, len(roots))
	for _, r := range roots {
		info := inspectFSPath(r.path, r.source, true, displayMap, aclMap)
		authorizedInfos = append(authorizedInfos, info)
	}

	resp := FSContextResponse{
		InFnos:           inFnos,
		OpenAPIAvailable: openAPI,
		AppName:          client.appName(),
		IsAdmin:          user.IsAdmin,
		UID:              user.UID,
		AuthorizedPaths:  authorizedInfos,
	}

	if hasTarget {
		authorized := !inFnos || findMatchingRoot(targetClean, roots) != ""
		info := inspectFSPath(targetClean, "", authorized, displayMap, aclMap)
		resp.Target = &info
	}
	return resp
}

func (runtime *Runtime) validateTargetDirectoryAccess(ctx context.Context, user GatewayUser, targetRaw string) error {
	targetClean, ok := cleanAbsPath(targetRaw)
	if !ok {
		return errors.New("targetDirectory must be an absolute path")
	}
	client := runtime.fnosClient()
	if !client.inFnos(user) {
		return nil
	}
	if client.available() && user.UID > 0 {
		aclMap, err := client.CheckUserACL(ctx, user.UID, []string{targetClean})
		if err == nil {
			if acl, found := aclMap[targetClean]; found && !acl.Writable {
				return errors.New("当前用户对该目录没有写入权限，请重新选择可写目录。")
			}
		}
	}
	if info, err := os.Stat(targetClean); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("所选目录不存在或尚未获得应用访问权限，请重新通过文件系统选择。")
		}
		return errors.New("应用无法访问所选目录，请先在文件系统选择器中完成授权。")
	} else if !info.IsDir() {
		return errors.New("目标路径不是目录，请重新选择文件夹。")
	} else if !localWritable(targetClean) {
		return errors.New("应用对该目录没有写入权限，请重新选择或授权可写目录。")
	}
	return nil
}

func (runtime *Runtime) listFSDirectory(ctx context.Context, user GatewayUser, rawPath, lang string, showHidden bool) (FSListResponse, error) {
	if hasDotDotSegment(rawPath) {
		return FSListResponse{}, fsError{status: http.StatusBadRequest, message: "路径不能包含上级目录跳转（..）"}
	}
	cleanPath, ok := cleanAbsPath(rawPath)
	if !ok {
		return FSListResponse{}, fsError{status: http.StatusBadRequest, message: "请提供有效的绝对目录路径"}
	}
	client := runtime.fnosClient()
	roots, inFnos, openAPI := runtime.collectFSRoots(ctx, user)
	matchedRoot := findMatchingRoot(cleanPath, roots)
	if inFnos && matchedRoot == "" {
		return FSListResponse{}, fsError{status: http.StatusForbidden, message: "该目录尚未授权给应用访问"}
	}
	if matchedRoot == "" {
		matchedRoot = "/"
	}

	info, err := os.Stat(cleanPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return FSListResponse{}, fsError{status: http.StatusNotFound, message: "目录不存在"}
		}
		if errors.Is(err, os.ErrPermission) {
			return FSListResponse{}, fsError{status: http.StatusForbidden, message: "应用无权访问该目录"}
		}
		return FSListResponse{}, fsError{status: http.StatusInternalServerError, message: "读取目录状态失败"}
	}
	if !info.IsDir() {
		return FSListResponse{}, fsError{status: http.StatusBadRequest, message: "目标路径不是文件夹"}
	}

	dirWritable := localWritable(cleanPath)
	if openAPI && user.UID > 0 {
		if aclMap, aclErr := client.CheckUserACL(ctx, user.UID, []string{cleanPath}); aclErr == nil {
			if acl, found := aclMap[cleanPath]; found {
				if !acl.Readable {
					return FSListResponse{}, fsError{status: http.StatusForbidden, message: "当前用户无权访问该目录"}
				}
				dirWritable = dirWritable && acl.Writable
			}
		}
	}

	rawEntries, err := os.ReadDir(cleanPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return FSListResponse{}, fsError{status: http.StatusForbidden, message: "应用无权列出该目录内容"}
		}
		return FSListResponse{}, fsError{status: http.StatusInternalServerError, message: "读取目录列表失败"}
	}

	type candidate struct {
		name string
		path string
	}
	candidates := make([]candidate, 0, len(rawEntries))
	for _, entry := range rawEntries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		childPath := filepath.Join(cleanPath, name)
		isDir := entry.IsDir()
		if !isDir && entry.Type()&os.ModeSymlink != 0 {
			if st, statErr := os.Stat(childPath); statErr == nil && st.IsDir() {
				if !inFnos || findMatchingRoot(childPath, roots) != "" {
					isDir = true
				}
			}
		}
		if !isDir {
			continue
		}
		if !localReadable(childPath) {
			continue
		}
		candidates = append(candidates, candidate{name: name, path: childPath})
	}
	sort.Slice(candidates, func(i, j int) bool {
		li := strings.ToLower(candidates[i].name)
		lj := strings.ToLower(candidates[j].name)
		if li != lj {
			return li < lj
		}
		return candidates[i].name < candidates[j].name
	})

	truncated := false
	if len(candidates) > maxDirListEntries {
		candidates = candidates[:maxDirListEntries]
		truncated = true
	}

	var childACLs map[string]fnosFileACL
	if openAPI && user.UID > 0 && len(candidates) > 0 {
		paths := make([]string, len(candidates))
		for i, c := range candidates {
			paths[i] = c.path
		}
		if checked, aclErr := client.CheckUserACL(ctx, user.UID, paths); aclErr == nil {
			childACLs = checked
		}
	}

	entries := make([]FSDirEntry, 0, len(candidates))
	for _, c := range candidates {
		writable := localWritable(c.path)
		if childACLs != nil {
			if acl, found := childACLs[c.path]; found {
				if !acl.Readable {
					continue
				}
				writable = writable && acl.Writable
			}
		}
		entries = append(entries, FSDirEntry{
			Name:     c.name,
			Path:     c.path,
			Writable: writable,
		})
	}

	displayPath := cleanPath
	rootDisplay := matchedRoot
	if openAPI {
		convertList := []string{cleanPath}
		if matchedRoot != cleanPath {
			convertList = append(convertList, matchedRoot)
		}
		if converted, convErr := client.ConvertPath(ctx, convertList, lang); convErr == nil {
			if v, ok := converted[cleanPath]; ok {
				displayPath = v
			}
			if v, ok := converted[matchedRoot]; ok {
				rootDisplay = v
			}
		}
	}

	breadcrumbs := buildBreadcrumbs(matchedRoot, rootDisplay, cleanPath)
	parent := ""
	if cleanPath != matchedRoot {
		p := filepath.Dir(cleanPath)
		if isWithinRoot(p, matchedRoot) {
			parent = p
		}
	}

	return FSListResponse{
		Path:        cleanPath,
		DisplayPath: displayPath,
		Root:        matchedRoot,
		Parent:      parent,
		Writable:    dirWritable,
		Truncated:   truncated,
		Breadcrumbs: breadcrumbs,
		Entries:     entries,
	}, nil
}

func (runtime *Runtime) createFSDirectory(ctx context.Context, user GatewayUser, rawParent, rawName, lang string) (FSPathInfo, error) {
	if hasDotDotSegment(rawParent) {
		return FSPathInfo{}, fsError{status: http.StatusBadRequest, message: "父目录路径不合法"}
	}
	parentClean, ok := cleanAbsPath(rawParent)
	if !ok {
		return FSPathInfo{}, fsError{status: http.StatusBadRequest, message: "请先选择有效的父目录"}
	}
	name := strings.TrimSpace(rawName)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || utf8.RuneCountInString(name) > 128 {
		return FSPathInfo{}, fsError{status: http.StatusBadRequest, message: "文件夹名称不合法，不能包含路径分隔符"}
	}

	client := runtime.fnosClient()
	roots, inFnos, openAPI := runtime.collectFSRoots(ctx, user)
	if inFnos && findMatchingRoot(parentClean, roots) == "" {
		return FSPathInfo{}, fsError{status: http.StatusForbidden, message: "该目录尚未授权给应用访问"}
	}
	info, err := os.Stat(parentClean)
	if err != nil || !info.IsDir() {
		return FSPathInfo{}, fsError{status: http.StatusBadRequest, message: "父目录不存在或无法访问"}
	}
	if !localWritable(parentClean) {
		return FSPathInfo{}, fsError{status: http.StatusForbidden, message: "应用在该目录下没有写入权限"}
	}
	if openAPI && user.UID > 0 {
		if aclMap, aclErr := client.CheckUserACL(ctx, user.UID, []string{parentClean}); aclErr == nil {
			if acl, found := aclMap[parentClean]; found && !acl.Writable {
				return FSPathInfo{}, fsError{status: http.StatusForbidden, message: "当前用户在该目录下没有写入权限"}
			}
		}
	}

	childPath := filepath.Join(parentClean, name)
	if err := os.Mkdir(childPath, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return FSPathInfo{}, fsError{status: http.StatusConflict, message: "同名文件夹已存在"}
		}
		if errors.Is(err, os.ErrPermission) {
			return FSPathInfo{}, fsError{status: http.StatusForbidden, message: "没有权限创建文件夹"}
		}
		return FSPathInfo{}, fsError{status: http.StatusInternalServerError, message: "创建文件夹失败"}
	}

	var displayMap map[string]string
	if openAPI {
		if converted, convErr := client.ConvertPath(ctx, []string{childPath}, lang); convErr == nil {
			displayMap = converted
		}
	}
	return inspectFSPath(childPath, "", true, displayMap, nil), nil
}

func inspectFSPath(cleanPath, source string, authorized bool, displayMap map[string]string, aclMap map[string]fnosFileACL) FSPathInfo {
	display := cleanPath
	if displayMap != nil {
		if v, ok := displayMap[cleanPath]; ok && v != "" {
			display = v
		}
	}
	name := filepath.Base(cleanPath)
	if cleanPath == "/" {
		name = "/"
	}
	info, err := os.Stat(cleanPath)
	exists := err == nil && info.IsDir()
	readable := exists && localReadable(cleanPath)
	writable := exists && localWritable(cleanPath)
	if aclMap != nil {
		if acl, ok := aclMap[cleanPath]; ok {
			readable = readable && acl.Readable
			writable = writable && acl.Writable
		}
	}
	return FSPathInfo{
		Path:        cleanPath,
		DisplayPath: display,
		Name:        name,
		Source:      source,
		Authorized:  authorized,
		Exists:      exists,
		Readable:    readable,
		Writable:    writable,
	}
}

func buildBreadcrumbs(rootPath, rootDisplay, currentPath string) []FSBreadcrumb {
	rootLabel := rootDisplay
	if rootLabel == "" {
		rootLabel = rootPath
	}
	crumbs := []FSBreadcrumb{{Name: rootLabel, Path: rootPath}}
	if currentPath == rootPath {
		return crumbs
	}
	rel, err := filepath.Rel(rootPath, currentPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return crumbs
	}
	acc := rootPath
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		acc = filepath.Join(acc, seg)
		crumbs = append(crumbs, FSBreadcrumb{Name: seg, Path: acc})
	}
	return crumbs
}

func splitEnvPaths(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, string(os.PathListSeparator))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if cleaned, ok := cleanAbsPath(part); ok {
			out = append(out, cleaned)
		}
	}
	return out
}

func cleanAbsPath(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') || !filepath.IsAbs(trimmed) {
		return "", false
	}
	return filepath.Clean(trimmed), true
}

func hasDotDotSegment(raw string) bool {
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func canonicalPath(path string) string {
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	// Resolve deepest existing ancestor when target doesn't exist yet.
	current := cleaned
	var tail []string
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return cleaned
		}
		tail = append([]string{filepath.Base(current)}, tail...)
		current = parent
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func isWithinRoot(path, root string) bool {
	cPath := canonicalPath(path)
	cRoot := canonicalPath(root)
	if cRoot == "/" {
		return strings.HasPrefix(cPath, "/")
	}
	return cPath == cRoot || strings.HasPrefix(cPath, cRoot+string(filepath.Separator))
}

func findMatchingRoot(path string, roots []fsRootEntry) string {
	best := ""
	for _, r := range roots {
		if isWithinRoot(path, r.path) {
			if len(r.path) > len(best) {
				best = r.path
			}
		}
	}
	return best
}

func localReadable(path string) bool {
	return syscall.Access(path, 4) == nil
}

func localWritable(path string) bool {
	return syscall.Access(path, 2) == nil
}
