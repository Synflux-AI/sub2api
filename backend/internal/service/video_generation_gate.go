package service

const videoGenerationPermissionMessage = "Video generation is not enabled for this group"

// VideoGenerationPermissionMessage 是分组未开启生视频时返回给调用方的固定文案。
func VideoGenerationPermissionMessage() string {
	return videoGenerationPermissionMessage
}

// GroupAllowsVideoGeneration 与 GroupAllowsImageGeneration 对称：无分组的 Key 放行，
// 有分组时只看 allow_video_generation，与生图开关互不影响。
func GroupAllowsVideoGeneration(group *Group) bool {
	return group == nil || group.AllowVideoGeneration
}

// IsVideoGenerationRequest 报告端点是否创建视频任务（Grok videos generations /
// edits / extensions、Seedance 创建、Muse 视频创建）。视频状态查询、内容下载与
// Seedance 删除不在其中。
func (e GrokMediaEndpoint) IsVideoGenerationRequest() bool {
	switch e {
	case GrokMediaEndpointVideosGenerations, GrokMediaEndpointVideosEdits, GrokMediaEndpointVideosExtensions,
		SeedanceEndpointCreate, MuseVideoEndpointCreate:
		return true
	default:
		return false
	}
}
