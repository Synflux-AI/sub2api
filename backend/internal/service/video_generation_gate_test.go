//go:build unit

package service

import "testing"

func TestGroupAllowsVideoGenerationIndependentOfImage(t *testing.T) {
	if !GroupAllowsVideoGeneration(nil) {
		t.Fatal("ungrouped keys must keep video access")
	}
	if GroupAllowsVideoGeneration(&Group{AllowImageGeneration: true}) {
		t.Fatal("image flag must not grant video generation")
	}
	if !GroupAllowsVideoGeneration(&Group{AllowVideoGeneration: true}) {
		t.Fatal("video flag must grant video generation")
	}
	if GroupAllowsImageGeneration(&Group{AllowVideoGeneration: true}) {
		t.Fatal("video flag must not grant image generation")
	}
}

func TestIsVideoGenerationRequest(t *testing.T) {
	video := []GrokMediaEndpoint{GrokMediaEndpointVideosGenerations, GrokMediaEndpointVideosEdits, GrokMediaEndpointVideosExtensions, SeedanceEndpointCreate, MuseVideoEndpointCreate}
	for _, e := range video {
		if !e.IsVideoGenerationRequest() || !e.IsGenerationRequest() {
			t.Fatalf("%s must be a video generation request", e)
		}
	}
	other := []GrokMediaEndpoint{GrokMediaEndpointImagesGenerations, GrokMediaEndpointImagesEdits, GrokMediaEndpointVideoStatus, GrokMediaEndpointVideoContent, SeedanceEndpointStatus, SeedanceEndpointDelete, MuseVideoEndpointStatus, MuseVideoEndpointContent}
	for _, e := range other {
		if e.IsVideoGenerationRequest() {
			t.Fatalf("%s must not be a video generation request", e)
		}
	}
}
