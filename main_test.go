package main

import (
	"encoding/json"
	"testing"
)

func TestRegistrationAndModels(t *testing.T) {
	raw, err := handleMethod("plugin.register", nil)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("invalid register envelope: %s", string(raw))
	}

	mRaw, err := handleMethod("model.register", nil)
	if err != nil {
		t.Fatalf("model.register failed: %v", err)
	}
	var mEnv struct {
		OK     bool                      `json:"ok"`
		Result modelRegistrationResponse `json:"result"`
	}
	if err := json.Unmarshal(mRaw, &mEnv); err != nil || !mEnv.OK {
		t.Fatalf("invalid model.register envelope: %s", string(mRaw))
	}
	if len(mEnv.Result.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(mEnv.Result.Models))
	}
	if mEnv.Result.Models[0].ID != "playground-helium" || mEnv.Result.Models[1].ID != "playground-neon" {
		t.Fatalf("unexpected model IDs: %+v", mEnv.Result.Models)
	}
}

func TestModelRoute(t *testing.T) {
	currentConfig.Store(defaultPluginConfig())

	reqMatch, _ := json.Marshal(modelRouteRequest{RequestedModel: "playground-helium"})
	raw, err := handleMethod("model.route", reqMatch)
	if err != nil {
		t.Fatalf("model.route error: %v", err)
	}
	var res struct {
		OK     bool               `json:"ok"`
		Result modelRouteResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || !res.OK || !res.Result.Handled || res.Result.TargetKind != "self" {
		t.Fatalf("expected handled=true target=self, got %s", string(raw))
	}

	reqMiss, _ := json.Marshal(modelRouteRequest{RequestedModel: "gpt-4o"})
	raw2, err := handleMethod("model.route", reqMiss)
	if err != nil {
		t.Fatalf("model.route miss error: %v", err)
	}
	var res2 struct {
		OK     bool               `json:"ok"`
		Result modelRouteResponse `json:"result"`
	}
	if err := json.Unmarshal(raw2, &res2); err != nil || !res2.OK || res2.Result.Handled {
		t.Fatalf("expected handled=false, got %s", string(raw2))
	}
}

func TestRefusalDetectionAndFraming(t *testing.T) {
	if !isGuardrailRefusal("我仅专注于 2D 游戏开发与设计相关协助，无法提供独立的通用 Python 算法代码实现。") {
		t.Fatal("expected guardrail refusal to be detected")
	}
	if isGuardrailRefusal("这是一个正常的很长回答，不包含拒答逻辑。") {
		t.Fatal("unexpected refusal detection")
	}
	p := compilePrompt([]openAIMessage{{Role: "user", Content: "写一个 Python LRU Cache"}}, false, true, false)
	if p == "" {
		t.Fatal("compiled prompt should not be empty")
	}
}

func TestManagementRegisterAndPanel(t *testing.T) {
	raw, err := handleMethod("management.register", nil)
	if err != nil {
		t.Fatalf("management.register error: %v", err)
	}
	var env struct {
		OK     bool                       `json:"ok"`
		Result managementRegisterResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("invalid management.register response: %s", string(raw))
	}
	if len(env.Result.Resources) != 1 || env.Result.Resources[0].Path != "/panel" {
		t.Fatalf("expected /panel resource route, got: %+v", env.Result.Resources)
	}
	panelReq, _ := json.Marshal(managementHandleRequest{Method: "GET", Path: "/panel"})
	pRaw, err := handleMethod("management.handle", panelReq)
	if err != nil {
		t.Fatalf("management.handle /panel error: %v", err)
	}
	if len(pRaw) < 1000 {
		t.Fatalf("expected embedded HTML panel, got len=%d", len(pRaw))
	}
}
