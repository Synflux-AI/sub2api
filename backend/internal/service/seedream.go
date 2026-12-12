package service

const (
	// SeedreamEndpointImagesGenerations 是方舟原生同步生图入口（POST /api/v3/images/generations）。
	SeedreamEndpointImagesGenerations GrokMediaEndpoint = "seedream_images_generations"
	// OpenAIEndpointCapabilitySeedreamImages 标识可承接方舟原生生图的账号能力。
	OpenAIEndpointCapabilitySeedreamImages OpenAIEndpointCapability = "seedream_images"
)

// IsSeedream 报告 endpoint 是否为方舟原生生图入口。
func (e GrokMediaEndpoint) IsSeedream() bool {
	return e == SeedreamEndpointImagesGenerations
}
