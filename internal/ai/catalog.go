package ai

import (
	"math"
	"strings"
)

const MinRequestCostIDR = int64(10)

// ModelInfo describes a model exposed by the KosmikPod OpenAI-compatible AI Gateway.
type ModelInfo struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	UpstreamModel   string `json:"upstream_model"`
	Description     string `json:"description"`
	ContextWindow   int    `json:"context_window"`
	PricePer1KIDR   int64  `json:"price_per_1k_idr"`
	MinChargeIDR    int64  `json:"min_charge_idr"`
	ProviderKeySet  bool   `json:"provider_key_set"`
	ExecutionMode   string `json:"execution_mode"` // "live_upstream" | "local_mock" | "unavailable"
}

var baseModels = []ModelInfo{
	{
		ID:            "kosmik-fast",
		Name:          "Kosmik Fast (Llama 3.3 70B)",
		Provider:      "groq",
		UpstreamModel: "llama-3.3-70b-versatile",
		Description:   "Model serba guna berlatensi sangat rendah via Groq LPU.",
		ContextWindow: 128_000,
		PricePer1KIDR: 25,
		MinChargeIDR:  MinRequestCostIDR,
	},
	{
		ID:            "llama-3.1-8b-instant",
		Name:          "Llama 3.1 8B Instant",
		Provider:      "groq",
		UpstreamModel: "llama-3.1-8b-instant",
		Description:   "Pilihan hemat dan cepat untuk klasifikasi, ringkasan, dan chatbot.",
		ContextWindow: 128_000,
		PricePer1KIDR: 10,
		MinChargeIDR:  MinRequestCostIDR,
	},
	{
		ID:            "gemini-4-hydrogen",
		Name:          "Gemini 4 Hydrogen",
		Provider:      "gemini",
		UpstreamModel: "gemini-4-hydrogen",
		Description:   "Model agentik cepat Google Gemini 4 dengan jendela konteks 1M token.",
		ContextWindow: 1_000_000,
		PricePer1KIDR: 20,
		MinChargeIDR:  MinRequestCostIDR,
	},
	{
		ID:            "gemini-4-neon",
		Name:          "Gemini 4 Neon",
		Provider:      "gemini",
		UpstreamModel: "gemini-4-neon",
		Description:   "Model penalaran & coding tingkat lanjut dari keluarga Google Gemini 4.",
		ContextWindow: 1_000_000,
		PricePer1KIDR: 45,
		MinChargeIDR:  MinRequestCostIDR,
	},
	{
		ID:            "openrouter-free-llama",
		Name:          "OpenRouter Llama 3.3 70B (Free Tier)",
		Provider:      "openrouter",
		UpstreamModel: "meta-llama/llama-3.3-70b-instruct:free",
		Description:   "Akses model terbuka 70B melalui jalur OpenRouter Free Tier.",
		ContextWindow: 128_000,
		PricePer1KIDR: 15,
		MinChargeIDR:  MinRequestCostIDR,
	},
	{
		ID:            "deepseek-r1-free",
		Name:          "DeepSeek R1 Reasoning (Free Tier)",
		Provider:      "openrouter",
		UpstreamModel: "deepseek/deepseek-r1:free",
		Description:   "Model reasoning berantai untuk analisis teknis & matematika via OpenRouter.",
		ContextWindow: 64_000,
		PricePer1KIDR: 30,
		MinChargeIDR:  MinRequestCostIDR,
	},
}

// ResolveModel looks up a model by gateway ID or upstream model identifier.
func ResolveModel(raw string) (ModelInfo, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return ModelInfo{}, false
	}
	for _, m := range baseModels {
		if strings.EqualFold(m.ID, target) || strings.EqualFold(m.UpstreamModel, target) {
			return m, true
		}
	}
	return ModelInfo{}, false
}

// ListModels returns the curated model catalog enriched with live vs local_mock execution status.
func ListModels(groqKey, geminiKey, openRouterKey string, allowLocalMock bool) []ModelInfo {
	out := make([]ModelInfo, 0, len(baseModels))
	for _, m := range baseModels {
		configured := hasProviderKey(m.Provider, groqKey, geminiKey, openRouterKey)
		switch {
		case configured:
			m.ProviderKeySet = true
			m.ExecutionMode = "live_upstream"
		case allowLocalMock:
			m.ExecutionMode = "local_mock"
		default:
			m.ExecutionMode = "unavailable"
		}
		out = append(out, m)
	}
	return out
}

func hasProviderKey(provider, groqKey, geminiKey, openRouterKey string) bool {
	switch provider {
	case "groq":
		return strings.TrimSpace(groqKey) != ""
	case "gemini":
		return strings.TrimSpace(geminiKey) != ""
	case "openrouter":
		return strings.TrimSpace(openRouterKey) != ""
	default:
		return false
	}
}

// CalculateCostIDR computes billed cost in Rupiah with a deterministic minimum charge per completion.
func CalculateCostIDR(promptTokens, completionTokens int, pricePer1K int64) int64 {
	total := promptTokens + completionTokens
	if total <= 0 {
		return MinRequestCostIDR
	}
	computed := int64(math.Ceil(float64(total) * float64(pricePer1K) / 1000.0))
	if computed < MinRequestCostIDR {
		return MinRequestCostIDR
	}
	return computed
}
