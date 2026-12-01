package multimodal

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseAnalysisResult(t *testing.T) {
	for _, test := range []struct {
		name     string
		content  string
		analysis string
		risk     RiskLevel
		evidence []string
	}{
		{
			name: "plain words never imply severity", content: "人员正常，没有危险或异常。",
			analysis: "人员正常，没有危险或异常。", risk: RiskLevelUnknown,
		},
		{
			name:     "fenced JSON with direct evidence",
			content:  "```JSON\r\n{\"analysis\":\" A person is gripping the rail. \",\"risk_level\":\" WARNING \",\"evidence\":[\"\",\" A hand is on the railing. \"],\"confidence\":0.95}\r\n```",
			analysis: "A person is gripping the rail.", risk: RiskLevelWarning, evidence: []string{"A hand is on the railing."},
		},
		{
			name:     "no evidence keeps risk unknown",
			content:  `{"analysis":"The floor is empty.","risk_level":"normal","evidence":["  "]}`,
			analysis: "The floor is empty.", risk: RiskLevelUnknown,
		},
		{
			name:     "malformed evidence preserves the description",
			content:  `{"analysis":"A cart by the wall.","risk_level":"danger","evidence":["A wheel is visible",123]}`,
			analysis: "A cart by the wall.", risk: RiskLevelUnknown,
		},
		{
			name:     "unrecognized level preserves useful evidence",
			content:  `{"analysis":"Visible smoke.","risk_level":"extreme","evidence":["Cloud near the ceiling"]}`,
			analysis: "Visible smoke.", risk: RiskLevelUnknown, evidence: []string{"Cloud near the ceiling"},
		},
		{
			name:     "truncated response remains readable",
			content:  `{"analysis":"Two people crossing the road."`,
			analysis: `{"analysis":"Two people crossing the road."`, risk: RiskLevelUnknown,
		},
		{
			name:     "embedded example does not imply severity",
			content:  `Sample: {"analysis":"Example fire.","risk_level":"danger","evidence":["Example flame"]}`,
			analysis: `Sample: {"analysis":"Example fire.","risk_level":"danger","evidence":["Example flame"]}`, risk: RiskLevelUnknown,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := parseAnalysisResult(test.content)
			require.Equal(t, test.analysis, result.Analysis)
			require.Equal(t, test.risk, result.RiskLevel)
			require.Equal(t, test.evidence, result.Evidence)
			require.Zero(t, result.Confidence)
		})
	}
}

func TestAnalysisResultOmitsUncalibratedConfidence(t *testing.T) {
	result := parseAnalysisResult(`{"analysis":"A parked bicycle.","risk_level":"caution","evidence":["Bicycle covers part of the walkway."],"confidence":0.9}`)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"camera_id":"","timestamp":0,"analysis":"A parked bicycle.","labels":null,
		"risk_level":"caution","evidence":["Bicycle covers part of the walkway."],"metadata":null
	}`, string(payload))
}
