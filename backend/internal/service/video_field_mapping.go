package service

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Muse 视频接入的账号级字段映射（存放在账号 extra 中，均为可选）。
//
//   - video_request_field_map：标准请求字段 → 上游请求字段路径，例如 {"aspect_ratio": "ratio"}
//   - video_response_field_map：标准响应字段 → 上游响应字段路径，例如 {"status": "data.state"}
//   - video_status_value_map：上游状态值 → 标准状态，例如 {"SUCCESS": "completed"}
//
// 未配置时按标准字段直接透传，行为与不做映射一致。
const (
	VideoRequestFieldMapExtraKey  = "video_request_field_map"
	VideoResponseFieldMapExtraKey = "video_response_field_map"
	VideoStatusValueMapExtraKey   = "video_status_value_map"

	museVideoFieldMapMaxEntries = 64
	museVideoFieldPathMaxLen    = 128
	museVideoStatusValueMaxLen  = 64
)

// museVideoRequestFieldAliases 是标准请求字段及其兼容别名。入口先把别名统一改为
// 标准字段，再套用账号的请求字段映射，保证同一请求在不同账号下结果一致。
var museVideoRequestFieldAliases = []struct {
	Standard string
	Aliases  []string
}{
	{"duration", []string{"seconds", "duration_seconds", "durationSeconds"}},
	{"aspect_ratio", []string{"ratio", "aspectRatio"}},
	{"reference_images", []string{"referenceImages", "images"}},
	{"reference_videos", []string{"referenceVideos", "videos"}},
	{"reference_audios", []string{"referenceAudios", "audios"}},
	{"input_reference", []string{"inputReference", "first_frame", "first_image_url", "firstImageUrl", "image"}},
	{"last_frame", []string{"lastFrame", "last_image_url", "lastImageUrl"}},
}

// MuseVideoResponseFields 是可在响应字段映射中配置的标准响应字段及其默认读取路径。
var museVideoResponseFieldDefaults = map[string][]string{
	"id":            {"id", "task_id"},
	"status":        {"status", "state"},
	"progress":      {"progress"},
	"seconds":       {"seconds", "video.duration", "duration"},
	"error.code":    {"error.code", "code", "failure_code"},
	"error.message": {"error.message", "failure_reason", "text"},
}

var museVideoStandardStatuses = map[string]bool{
	MuseVideoStatusQueued:     true,
	MuseVideoStatusInProgress: true,
	MuseVideoStatusCompleted:  true,
	MuseVideoStatusFailed:     true,
}

// 路径只允许字母、数字、_、- 与点号分隔的多级路径，避免 gjson / sjson 的通配、
// 修饰符等语法被误用。
var museVideoFieldPathSegment = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// museVideoFieldMapping 是从账号 extra 解析出的映射配置。
type museVideoFieldMapping struct {
	Request  map[string]string
	Response map[string]string
	Status   map[string]string // key 已转小写
}

func validMuseVideoFieldPath(path string, allowNested bool) bool {
	if path == "" || len(path) > museVideoFieldPathMaxLen {
		return false
	}
	segments := strings.Split(path, ".")
	if !allowNested && len(segments) > 1 {
		return false
	}
	for _, seg := range segments {
		if !museVideoFieldPathSegment.MatchString(seg) {
			return false
		}
	}
	return true
}

func museVideoStringMap(raw any) (map[string]string, bool) {
	if raw == nil {
		return nil, true
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(obj))
	for k, v := range obj {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(s)
	}
	return out, true
}

func museVideoMappingError(key, format string, args ...any) error {
	return infraerrors.BadRequest("VIDEO_FIELD_MAPPING_INVALID", key+": "+fmt.Sprintf(format, args...))
}

// ValidateMuseVideoFieldMappingExtra 校验账号 extra 中的 Muse 视频字段映射配置。
func ValidateMuseVideoFieldMappingExtra(extra map[string]any) error {
	if extra == nil {
		return nil
	}
	if raw, exists := extra[VideoRequestFieldMapExtraKey]; exists {
		m, ok := museVideoStringMap(raw)
		if !ok {
			return museVideoMappingError(VideoRequestFieldMapExtraKey, "must be an object of string values")
		}
		if len(m) > museVideoFieldMapMaxEntries {
			return museVideoMappingError(VideoRequestFieldMapExtraKey, "at most %d entries", museVideoFieldMapMaxEntries)
		}
		targets := make(map[string]string, len(m))
		for src, dst := range m {
			if !validMuseVideoFieldPath(src, false) {
				return museVideoMappingError(VideoRequestFieldMapExtraKey, "source field %q must be a top-level field name (letters, digits, _ or -)", src)
			}
			if !validMuseVideoFieldPath(dst, true) {
				return museVideoMappingError(VideoRequestFieldMapExtraKey, "target path %q may only contain letters, digits, _, - and dots", dst)
			}
			if src == "model" || dst == "model" || strings.HasPrefix(dst, "model.") {
				return museVideoMappingError(VideoRequestFieldMapExtraKey, "model is rewritten by the model mapping and cannot be mapped here")
			}
			if prev, dup := targets[dst]; dup {
				return museVideoMappingError(VideoRequestFieldMapExtraKey, "fields %q and %q map to the same target %q", prev, src, dst)
			}
			targets[dst] = src
		}
	}
	if raw, exists := extra[VideoResponseFieldMapExtraKey]; exists {
		m, ok := museVideoStringMap(raw)
		if !ok {
			return museVideoMappingError(VideoResponseFieldMapExtraKey, "must be an object of string values")
		}
		for std, path := range m {
			if _, known := museVideoResponseFieldDefaults[std]; !known {
				return museVideoMappingError(VideoResponseFieldMapExtraKey, "unknown standard field %q (allowed: %s)", std, strings.Join(MuseVideoResponseFieldNames(), ", "))
			}
			if !validMuseVideoFieldPath(path, true) {
				return museVideoMappingError(VideoResponseFieldMapExtraKey, "path %q may only contain letters, digits, _, - and dots", path)
			}
		}
	}
	if raw, exists := extra[VideoStatusValueMapExtraKey]; exists {
		m, ok := museVideoStringMap(raw)
		if !ok {
			return museVideoMappingError(VideoStatusValueMapExtraKey, "must be an object of string values")
		}
		if len(m) > museVideoFieldMapMaxEntries {
			return museVideoMappingError(VideoStatusValueMapExtraKey, "at most %d entries", museVideoFieldMapMaxEntries)
		}
		seen := make(map[string]bool, len(m))
		for upstream, std := range m {
			if upstream == "" || len(upstream) > museVideoStatusValueMaxLen {
				return museVideoMappingError(VideoStatusValueMapExtraKey, "upstream status value must be 1-%d characters", museVideoStatusValueMaxLen)
			}
			if !museVideoStandardStatuses[std] {
				return museVideoMappingError(VideoStatusValueMapExtraKey, "status %q must map to one of queued, in_progress, completed, failed", upstream)
			}
			lower := strings.ToLower(upstream)
			if seen[lower] {
				return museVideoMappingError(VideoStatusValueMapExtraKey, "status value %q is configured more than once (matching is case-insensitive)", upstream)
			}
			seen[lower] = true
		}
	}
	return nil
}

// MuseVideoResponseFieldNames 返回可配置的标准响应字段名（已排序）。
func MuseVideoResponseFieldNames() []string {
	names := make([]string, 0, len(museVideoResponseFieldDefaults))
	for k := range museVideoResponseFieldDefaults {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// museVideoFieldMappingFromAccount 读取账号的映射配置。保存时已校验；这里仍逐项
// 过滤，绕过后台直接写库的非法配置被忽略，不影响请求。
func museVideoFieldMappingFromAccount(account *Account) museVideoFieldMapping {
	var out museVideoFieldMapping
	if account == nil || account.Extra == nil {
		return out
	}
	if m, ok := museVideoStringMap(account.Extra[VideoRequestFieldMapExtraKey]); ok && len(m) > 0 {
		out.Request = make(map[string]string, len(m))
		targets := map[string]bool{}
		for src, dst := range m {
			if validMuseVideoFieldPath(src, false) && validMuseVideoFieldPath(dst, true) &&
				src != "model" && dst != "model" && !strings.HasPrefix(dst, "model.") && !targets[dst] {
				out.Request[src] = dst
				targets[dst] = true
			}
		}
	}
	if m, ok := museVideoStringMap(account.Extra[VideoResponseFieldMapExtraKey]); ok && len(m) > 0 {
		out.Response = make(map[string]string, len(m))
		for std, path := range m {
			if _, known := museVideoResponseFieldDefaults[std]; known && validMuseVideoFieldPath(path, true) {
				out.Response[std] = path
			}
		}
	}
	if m, ok := museVideoStringMap(account.Extra[VideoStatusValueMapExtraKey]); ok && len(m) > 0 {
		out.Status = make(map[string]string, len(m))
		for upstream, std := range m {
			if upstream != "" && museVideoStandardStatuses[std] {
				out.Status[strings.ToLower(upstream)] = std
			}
		}
	}
	return out
}

// normalizeMuseVideoRequestBody 把兼容别名统一改为标准字段。标准字段已存在时
// 以标准字段为准，别名被删除。
func normalizeMuseVideoRequestBody(body []byte) ([]byte, error) {
	var err error
	for _, entry := range museVideoRequestFieldAliases {
		std := gjson.GetBytes(body, entry.Standard)
		value := std
		for _, alias := range entry.Aliases {
			v := gjson.GetBytes(body, alias)
			if !v.Exists() {
				continue
			}
			if (!value.Exists() || value.Type == gjson.Null) && v.Type != gjson.Null {
				value = v
			}
			if body, err = sjson.DeleteBytes(body, alias); err != nil {
				return nil, err
			}
		}
		if value.Exists() && value.Raw != std.Raw {
			if body, err = sjson.SetRawBytes(body, entry.Standard, []byte(value.Raw)); err != nil {
				return nil, err
			}
		}
	}
	return body, nil
}

// applyMuseVideoRequestFieldMap 按账号请求映射把标准字段移到上游字段。先取出全部
// 源值再统一写入，避免 a→b、b→c 这样的映射串联；目标已存在时以源值覆盖。
func applyMuseVideoRequestFieldMap(body []byte, mapping map[string]string) ([]byte, error) {
	if len(mapping) == 0 {
		return body, nil
	}
	sources := make([]string, 0, len(mapping))
	for src := range mapping {
		sources = append(sources, src)
	}
	sort.Strings(sources)
	type move struct {
		dst string
		raw string
	}
	moves := make([]move, 0, len(sources))
	var err error
	for _, src := range sources {
		dst := mapping[src]
		if dst == src {
			continue
		}
		v := gjson.GetBytes(body, src)
		if !v.Exists() {
			continue
		}
		moves = append(moves, move{dst: dst, raw: v.Raw})
		if body, err = sjson.DeleteBytes(body, src); err != nil {
			return nil, err
		}
	}
	for _, m := range moves {
		if body, err = sjson.SetRawBytes(body, m.dst, []byte(m.raw)); err != nil {
			return nil, err
		}
	}
	return body, nil
}

// lookup 按响应映射读取标准字段：先读映射路径，读不到再按默认路径。
func (m museVideoFieldMapping) lookup(root gjson.Result, std string) gjson.Result {
	if path := m.Response[std]; path != "" {
		if v := root.Get(path); v.Exists() && v.Type != gjson.Null {
			return v
		}
	}
	for _, path := range museVideoResponseFieldDefaults[std] {
		if v := root.Get(path); v.Exists() && v.Type != gjson.Null {
			return v
		}
	}
	return gjson.Result{}
}

// normalizeStatus 先按账号状态值映射，再按内置规则识别。
func (m museVideoFieldMapping) normalizeStatus(raw string) string {
	if std := m.Status[strings.ToLower(strings.TrimSpace(raw))]; std != "" {
		return std
	}
	return normalizeOpenAIVideosStatus(raw)
}
