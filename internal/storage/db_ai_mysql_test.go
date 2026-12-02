package storage

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lalmax-pro/lalmax-nvr/internal/ai/multimodal"
	"github.com/stretchr/testify/require"
)

func TestMySQLAIAnalysisLongMetadata(t *testing.T) {
	dsn := os.Getenv("LALMAX_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LALMAX_TEST_MYSQL_DSN to verify metadata storage on MySQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := Open(ctx, DatabaseOptions{Driver: DriverMySQL, DSN: dsn, MaxOpenConns: 2})
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, db.Init(ctx))

	cameraID := "ai-metadata-test-" + time.Now().UTC().Format("150405.000000000")
	defer func() {
		_, err := db.execContext(ctx, "DELETE FROM ai_analyses WHERE camera_id = ?", cameraID)
		require.NoError(t, err)
	}()
	analysis := multimodal.AnalysisResult{
		CameraID:  cameraID,
		Analysis:  "The objects leave less space near the doorway.",
		RiskLevel: multimodal.RiskLevelCaution,
		Evidence:  []string{strings.TrimSpace(strings.Repeat("An object partially obstructs the doorway. ", 8))},
		Metadata:  map[string]string{"provider": "mysql-test"},
	}
	require.Greater(t, len(analysis.Evidence[0]), 191)
	require.NoError(t, db.InsertAIAnalysis(ctx, analysis))
	require.NoError(t, db.Init(ctx))
	results, total, err := db.ListAIAnalyses(ctx, AIHistoryFilter{CameraID: cameraID})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, results, 1)
	require.Equal(t, analysis.RiskLevel, results[0].RiskLevel)
	require.Equal(t, analysis.Evidence, results[0].Evidence)
	require.Equal(t, analysis.Metadata, results[0].Metadata)
}
