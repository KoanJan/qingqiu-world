package memory

import (
	"context"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"
)

func loadDailyVectors(ctx context.Context, rows []model.DailyMemory) error {
	if !embedding.Managed() {
		return nil
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	vectors, err := embedding.LoadVectors(ctx, database.DB, model.EmbeddingDailyMemory, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].Embedding = vectors[rows[i].ID]
	}
	return nil
}

func loadCognitiveVectors(ctx context.Context, rows []model.CognitiveMemory, impressions bool) error {
	if !embedding.Managed() {
		return nil
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	vectors, err := embedding.LoadVectors(ctx, database.DB, model.EmbeddingCognitiveMemory, ids)
	if err != nil {
		return err
	}
	var impressionVectors map[int64][]byte
	if impressions {
		impressionVectors, err = embedding.CurrentImpressions(ctx, database.DB, ids)
		if err != nil {
			return err
		}
	}
	for i := range rows {
		rows[i].Embedding = vectors[rows[i].ID]
		rows[i].ImpressionEmbedding = impressionVectors[rows[i].ID]
	}
	return nil
}
