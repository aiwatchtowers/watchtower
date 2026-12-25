package digest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// cloudPlanner plans every call for the cloud, whatever StaysLocal says.
type cloudPlanner struct{ limitGenerator }

func (*cloudPlanner) PlanCall(ctx context.Context) (context.Context, bool) {
	return WithCloudPlan(ctx), false
}

func TestPlanCall_FallsBackToStaysLocal(t *testing.T) {
	ctx := WithSource(context.Background(), "digest.channel")
	for name, tc := range map[string]struct {
		gen   Generator
		local bool
	}{
		"local":         {&limitGenerator{}, true},
		"cloud":         {&limitGenerator{cloud: true}, false},
		"local wrapped": {WithCallTimeout(&limitGenerator{}, time.Minute), true},
		"no opinion":    {&fastGenerator{}, false},
	} {
		planned, local := PlanCall(ctx, tc.gen)
		assert.Equal(t, tc.local, local, name)
		assert.Equal(t, ctx, planned, name)
		assert.False(t, CloudPlanned(planned), name)
	}
}

func TestPlanCall_AsksTheGeneratorsOwnPlan(t *testing.T) {
	ctx := WithSource(context.Background(), "digest.channel")
	for name, gen := range map[string]Generator{
		"bare": &cloudPlanner{}, "wrapped": WithCallTimeout(&cloudPlanner{}, time.Minute),
	} {
		planned, local := PlanCall(ctx, gen)
		assert.False(t, local, name)
		assert.True(t, CloudPlanned(planned), name)
		source, _ := SourceFromContext(planned)
		assert.Equal(t, "digest.channel", source, name)
	}
}
