package multimodal

import (
	"encoding/json"
	"strings"
)

// NormalizeRiskLevel maps unrecognized values to the reserved unknown level.
func NormalizeRiskLevel(value string) RiskLevel {
	level := RiskLevel(strings.ToLower(strings.TrimSpace(value)))
	switch level {
	case RiskLevelNormal, RiskLevelCaution, RiskLevelWarning, RiskLevelDanger:
		return level
	default:
		return RiskLevelUnknown
	}
}

func parseAnalysisResult(content string) AnalysisResult {
	content = strings.TrimSpace(content)
	fallback := AnalysisResult{Analysis: content, Labels: extractLabels(content), RiskLevel: RiskLevelUnknown}
	var structured struct {
		Analysis  json.RawMessage `json:"analysis"`
		RiskLevel json.RawMessage `json:"risk_level"`
		Evidence  json.RawMessage `json:"evidence"`
	}
	var analysis string
	if err := json.Unmarshal([]byte(analysisJSON(content)), &structured); err != nil {
		return fallback
	}
	if err := json.Unmarshal(structured.Analysis, &analysis); err != nil || strings.TrimSpace(analysis) == "" {
		return fallback
	}

	analysis = strings.TrimSpace(analysis)
	result := AnalysisResult{Analysis: analysis, Labels: extractLabels(analysis), RiskLevel: RiskLevelUnknown}
	var evidence []string
	if err := json.Unmarshal(structured.Evidence, &evidence); err != nil {
		return result
	}
	for _, observation := range evidence {
		if observation = strings.TrimSpace(observation); observation != "" {
			result.Evidence = append(result.Evidence, observation)
		}
	}
	var level string
	if len(result.Evidence) > 0 && json.Unmarshal(structured.RiskLevel, &level) == nil {
		result.RiskLevel = NormalizeRiskLevel(level)
	}
	return result
}

func analysisJSON(content string) string {
	opening, body, separated := strings.Cut(content, "\n")
	opening = strings.TrimSpace(opening)
	if separated && (strings.EqualFold(opening, "```json") || opening == "```") {
		if enclosed, closed := strings.CutSuffix(body, "\n```"); closed {
			return enclosed
		}
	}
	return content
}
