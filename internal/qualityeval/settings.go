package qualityeval

import (
	"os"
	"strconv"

	"mrinspect/internal/config"
)

// PromptBudgetFactorEnv names the environment variable read directly by
// prompt.PromptBudgetForModel.
const PromptBudgetFactorEnv = "MRI_PROMPT_BUDGET_FACTOR"

// SettingsFromConfig returns the review settings that decide whether a stored
// result is still valid, each from where the review itself reads it.
func SettingsFromConfig(cfg config.Config) InputSettings {
	return InputSettings{
		ServiceName:        cfg.Service.Name,
		ServiceType:        cfg.Service.Type,
		MaxOutputTokens:    strconv.Itoa(cfg.Providers[cfg.AIProvider].MaxTokens),
		DiffPromptShare:    cfg.DiffPromptShare,
		PromptBudgetFactor: os.Getenv(PromptBudgetFactorEnv),
		ModelLimits:        cfg.ModelLimits,
	}
}

// ReportHeader lists the provider, the model and the settings for the report,
// which is in Traditional Chinese.
func ReportHeader(provider, model string, s InputSettings) []HeaderLine {
	return []HeaderLine{
		{Name: "provider", Value: provider},
		{Name: "模型", Value: model},
		{Name: "服務名稱", Value: s.ServiceName},
		{Name: "服務類型", Value: s.ServiceType},
		{Name: "輸出 token 上限", Value: s.MaxOutputTokens},
		{Name: "diff 佔 prompt 的比例", Value: s.DiffPromptShare},
		{Name: "prompt 預算係數", Value: s.PromptBudgetFactor},
		{Name: "模型上限表", Value: s.ModelLimits},
	}
}

// CaseInputs returns the input hashes in the same order as cases.
func CaseInputs(cases []Case, s InputSettings, projectsDir string) ([]string, error) {
	projects, err := projectsHash(projectsDir)
	if err != nil {
		return nil, err
	}
	inputs := make([]string, len(cases))
	for i, c := range cases {
		inputs[i] = inputHash(c, s, projects)
	}
	return inputs, nil
}
