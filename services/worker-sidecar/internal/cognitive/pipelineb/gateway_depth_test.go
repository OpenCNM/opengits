package pipelineb

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/platform/client"
)

type captureGateway struct {
	purpose   string
	variables map[string]any
}

func (c *captureGateway) Complete(_ context.Context, purpose string, variables map[string]any, _ *string) (client.LlmTextResult, error) {
	c.purpose = purpose
	c.variables = variables
	return client.LlmTextResult{Text: `{"chapters":[{"name":"第 1 章: 桩","summary":"s","files":["a.go"],"phase":"入门"}]}`}, nil
}

func (c *captureGateway) Generate(_ context.Context, purpose string, variables map[string]any, _ *string, out any) error {
	c.purpose = purpose
	c.variables = variables
	obj := map[string]any{
		"chapters": []any{map[string]any{
			"name": "第 1 章: 桩", "summary": "s", "files": []any{"a.go"}, "phase": "入门",
		}},
	}
	*out.(*map[string]any) = obj
	return nil
}

func TestGatewayTeachingDepthThreading(t *testing.T) {
	tests := []struct {
		name       string
		depth      string
		wantVarVal any
	}{
		{name: "overview 透传", depth: "overview", wantVarVal: "overview"},
		{name: "standard 透传", depth: "standard", wantVarVal: "standard"},
		{name: "deep 透传", depth: "deep", wantVarVal: "deep"},
		{name: "空值省略变量（零注入面）", depth: "", wantVarVal: nil},
	}

	for _, tt := range tests {
		t.Run("planner "+tt.name, func(t *testing.T) {
			gw := &captureGateway{}
			gp := &GatewayPlanner{Client: gw, TeachingDepth: tt.depth, Pacing: "normal"}
			_, err := gp.Plan(context.Background(), "skeleton", nil, "", "zh-CN")
			require.NoError(t, err)
			assert.Equal(t, OutlinePlanPurpose, gw.purpose)
			assert.Equal(t, tt.wantVarVal, gw.variables["teachingDepth"])
		})
		t.Run("model "+tt.name, func(t *testing.T) {
			gw := &captureGateway{}
			gm := &GatewayModel{Client: gw, TeachingDepth: tt.depth}
			_, err := gm.Complete(context.Background(), ModelRequest{
				RepoMap:        &RepoMap{RepoName: "r"},
				TargetLanguage: "zh-CN",
			})
			require.NoError(t, err)
			assert.Equal(t, OutlinePurpose, gw.purpose)
			assert.Equal(t, tt.wantVarVal, gw.variables["teachingDepth"])
		})
	}
}

func TestHandlerForReqThreading(t *testing.T) {
	base := &GatewayPlanner{Client: &captureGateway{}}
	h := &Handler{
		plannerFor: func(string) PlannerModel { return base },
		modelFor:   func(string) OutlineModel { return &GatewayModel{Client: &captureGateway{}} },
	}

	gp, ok := h.plannerForReq(reqModelOverrides{
		UserID:           "user-1",
		CustomPrompt:     "聚焦网络层",
		Pacing:           "compact",
		TeachingDepth:    "deep",
		LearnerArchetype: "architecture_overview",
	}).(*GatewayPlanner)
	require.True(t, ok)
	assert.Equal(t, "聚焦网络层", gp.CustomPrompt)
	assert.Equal(t, "compact", gp.Pacing)
	assert.Equal(t, "deep", gp.TeachingDepth)
	assert.Equal(t, "architecture_overview", gp.LearnerArchetype)

	gm, ok := h.modelForReq(reqModelOverrides{
		UserID:           "user-1",
		CustomPrompt:     "聚焦网络层",
		TeachingDepth:    "overview",
		LearnerArchetype: "deep_dive_internals",
		Pacing:           "detailed",
	}).(*GatewayModel)
	require.True(t, ok)
	assert.Equal(t, "聚焦网络层", gm.CustomPrompt)
	assert.Equal(t, "overview", gm.TeachingDepth)
	assert.Equal(t, "deep_dive_internals", gm.LearnerArchetype)
	assert.Equal(t, "detailed", gm.Pacing)
}

func TestGatewayLearnerArchetypeThreading(t *testing.T) {
	archetypes := []string{
		"architecture_overview",
		"deep_dive_internals",
		"cross_language_migrant",
		"pedagogical_beginner",
	}

	for _, at := range archetypes {
		t.Run("model "+at, func(t *testing.T) {
			gw := &captureGateway{}
			gm := &GatewayModel{Client: gw, LearnerArchetype: at, Pacing: "compact"}
			_, err := gm.Complete(context.Background(), ModelRequest{
				RepoMap:        &RepoMap{RepoName: "r"},
				TargetLanguage: "zh-CN",
			})
			require.NoError(t, err)
			assert.Equal(t, OutlinePurpose, gw.purpose)
			assert.Equal(t, at, gw.variables["learnerArchetype"])
			assert.Equal(t, "compact", gw.variables["pacing"])
		})

		t.Run("planner "+at, func(t *testing.T) {
			gw := &captureGateway{}
			gp := &GatewayPlanner{Client: gw, LearnerArchetype: at}
			_, err := gp.Plan(context.Background(), "skeleton", nil, "", "zh-CN")
			require.NoError(t, err)
			assert.Equal(t, OutlinePlanPurpose, gw.purpose)
			assert.Equal(t, at, gw.variables["learnerArchetype"])
		})
	}
}

type samplerCaptureGateway struct {
	variables map[string]any
}

func (c *samplerCaptureGateway) Complete(_ context.Context, _ string, _ map[string]any, _ *string) (client.LlmTextResult, error) {
	return client.LlmTextResult{}, errors.New("not implemented")
}

func (c *samplerCaptureGateway) Generate(_ context.Context, _ string, variables map[string]any, _ *string, out any) error {
	c.variables = variables
	ptr, ok := out.(*OutlineSamplerResult)
	if !ok {
		return errors.New("out must be *OutlineSamplerResult")
	}
	*ptr = OutlineSamplerResult{ArchitectureArchetype: "stub", NeedFiles: []string{"a.go"}}
	return nil
}

func TestGatewaySamplerConditionThreading(t *testing.T) {
	tests := []struct {
		name             string
		teachingDepth    string
		archetype        string
		customPrompt     string
		wantDepth        any
		wantArchetype    any
		wantCustomPrompt any
	}{
		{
			name:             "三字段全透传",
			teachingDepth:    "deep",
			archetype:        "deep_dive_internals",
			customPrompt:     "聚焦编译器管线",
			wantDepth:        "deep",
			wantArchetype:    "deep_dive_internals",
			wantCustomPrompt: "聚焦编译器管线",
		},
		{
			name:          "仅教学深度，其余缺席",
			teachingDepth: "overview",
			wantDepth:     "overview",
			wantArchetype: nil,
		},
		{
			name: "空值全部省略（零注入面）",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw := &samplerCaptureGateway{}
			gs := &GatewaySampler{
				Client:           gw,
				TeachingDepth:    tt.teachingDepth,
				LearnerArchetype: tt.archetype,
				CustomPrompt:     tt.customPrompt,
			}
			_, err := gs.SampleCoreFiles(context.Background(), SampleRequest{
				Skeleton: "skeleton",
				Readme:   "# README",
				Prefix:   "packages/core",
			})
			require.NoError(t, err)
			assert.Equal(t, "skeleton", gw.variables["skeleton"])
			assert.Equal(t, "# README", gw.variables["readme"])
			assert.Equal(t, "packages/core", gw.variables["prefix"])
			assert.Equal(t, tt.wantDepth, gw.variables["teachingDepth"])
			assert.Equal(t, tt.wantArchetype, gw.variables["learnerArchetype"])
			assert.Equal(t, tt.wantCustomPrompt, gw.variables["customPrompt"])
		})
	}
}

func TestHandlerSamplerForReqThreading(t *testing.T) {
	gw := &samplerCaptureGateway{}
	base := &GatewaySampler{Client: gw}
	h := &Handler{
		sampler:    base,
		samplerFor: func(string) OutlineSampler { return base },
	}

	s := h.samplerForReq(reqModelOverrides{
		UserID:           "user-1",
		CustomPrompt:     "聚焦网络层",
		TeachingDepth:    "deep",
		LearnerArchetype: "architecture_overview",
	})
	cloned, ok := s.(*GatewaySampler)
	require.True(t, ok)
	assert.Equal(t, "聚焦网络层", cloned.CustomPrompt)
	assert.Equal(t, "deep", cloned.TeachingDepth)
	assert.Equal(t, "architecture_overview", cloned.LearnerArchetype)

	res, err := cloned.SampleCoreFiles(context.Background(), SampleRequest{Skeleton: "s", Readme: "r"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "deep", gw.variables["teachingDepth"], "挂载条件必须注入网关 vars")
	assert.NotNil(t, h.samplerForReq(reqModelOverrides{UserID: "user-2"}), "条件全空且基础采样器存在时仍返回采样器")
}

func TestGatewayStylePresetThreading(t *testing.T) {
	tests := []struct {
		name      string
		preset    string
		wantValue any
	}{
		{name: "cheatsheet 透传", preset: StylePresetCheatsheet, wantValue: StylePresetCheatsheet},
		{name: "空值省略 stylePreset", preset: "", wantValue: nil},
	}

	for _, tt := range tests {
		t.Run("sampler_"+tt.name, func(t *testing.T) {
			sgw := &samplerCaptureGateway{}
			h := &Handler{samplerFor: func(string) OutlineSampler { return &GatewaySampler{Client: sgw} }}
			s := h.samplerForReq(reqModelOverrides{UserID: "u", TeachingDepth: "standard", TranscriptionPreset: tt.preset})
			_, err := s.SampleCoreFiles(context.Background(), SampleRequest{Skeleton: "sk", Readme: "rm", TranscriptionPreset: tt.preset})
			require.NoError(t, err)
			assert.Equal(t, tt.wantValue, sgw.variables["stylePreset"])
		})

		t.Run("planner_"+tt.name, func(t *testing.T) {
			gw := &captureGateway{}
			h := &Handler{plannerFor: func(string) PlannerModel { return &GatewayPlanner{Client: gw} }}
			p := h.plannerForReq(reqModelOverrides{UserID: "u", Pacing: "normal", TeachingDepth: "standard", TranscriptionPreset: tt.preset})
			_, err := p.Plan(context.Background(), "sk", nil, "", "zh-CN")
			require.NoError(t, err)
			assert.Equal(t, tt.wantValue, gw.variables["stylePreset"])
		})

		t.Run("model_"+tt.name, func(t *testing.T) {
			gw := &captureGateway{}
			h := &Handler{modelFor: func(string) OutlineModel { return &GatewayModel{Client: gw} }}
			m := h.modelForReq(reqModelOverrides{UserID: "u", TeachingDepth: "standard", Pacing: "normal", TranscriptionPreset: tt.preset})
			_, err := m.Complete(context.Background(), ModelRequest{
				RepoMap:        &RepoMap{RepoName: "r"},
				TargetLanguage: "zh-CN",
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantValue, gw.variables["stylePreset"])
		})
	}
}
