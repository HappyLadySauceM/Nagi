// Package shadowcapture assembles diagnostic model input without invoking a model.
package shadowcapture

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
)

// Capture reads an ordinary, recently ingested group trigger. Call with the
// source operator's authorized scope immediately after ingest has committed.
func Capture(ctx context.Context, repo *intentinfra.DecisionsRepo, source intentinfra.RelationShadowSource) (application.RelationShadowInput, error) {
	in, active, err := repo.ReadRelationShadowSource(ctx, source, application.RelationShadowHistoryAge, application.RelationShadowHistoryLimit+1)
	if err != nil {
		return application.RelationShadowInput{}, err
	}
	return application.BuildRelationShadowInput(in, active)
}
