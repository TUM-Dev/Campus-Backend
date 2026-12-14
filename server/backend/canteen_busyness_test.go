package backend

import (
	"context"
	"math"
	"testing"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetCanteenBusynessWithMySQL(t *testing.T) {
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	server := CampusServer{db: db}

	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	// Tuesday 2026-11-17 at 12:05 Berlin (weekday=1, bucket=48 -> 12:00).
	now := time.Date(2026, time.November, 17, 12, 5, 0, 0, berlin)

	require.NoError(t, db.Create(&model.CanteenHeadCount{
		CanteenId: "mensa-garching",
		Count:     750,
		MaxCount:  1000,
		Percent:   75,
		Timestamp: now.Add(-2 * time.Minute),
	}).Error)

	// Two recent Tuesdays (7d and 14d ago), one closed/holiday Tuesday (avg_count=0 all day -> excluded),
	// today's partial sample (must be excluded), and one stale sample older than 84 days (must be excluded).
	history := []model.CanteenHeadCountHistory{
		{CanteenID: "mensa-garching", SampleDate: "2026-11-10", Bucket: 48, Weekday: 1, AvgCount: 600, AvgPercent: 60, SampleCount: 3},
		{CanteenID: "mensa-garching", SampleDate: "2026-11-03", Bucket: 48, Weekday: 1, AvgCount: 400, AvgPercent: 40, SampleCount: 3},
		{CanteenID: "mensa-garching", SampleDate: "2026-10-27", Bucket: 48, Weekday: 1, AvgCount: 0, AvgPercent: 0, SampleCount: 3},
		{CanteenID: "mensa-garching", SampleDate: "2026-11-17", Bucket: 48, Weekday: 1, AvgCount: 950, AvgPercent: 95, SampleCount: 1},
		{CanteenID: "mensa-garching", SampleDate: "2026-08-01", Bucket: 48, Weekday: 1, AvgCount: 100, AvgPercent: 10, SampleCount: 3},
		// Upcoming lunch slots: 12:30 (bucket 50, 80%) and 13:15 (bucket 53, 35% -> best upcoming).
		{CanteenID: "mensa-garching", SampleDate: "2026-11-10", Bucket: 50, Weekday: 1, AvgCount: 800, AvgPercent: 80, SampleCount: 3},
		{CanteenID: "mensa-garching", SampleDate: "2026-11-10", Bucket: 53, Weekday: 1, AvgCount: 350, AvgPercent: 35, SampleCount: 3},
		// Previously recorded weekend traffic must not produce lunch recommendations.
		{CanteenID: "mensa-garching", SampleDate: "2026-11-14", Bucket: 50, Weekday: 5, AvgCount: 20, AvgPercent: 2, SampleCount: 1},
		{CanteenID: "mensa-garching", SampleDate: "2026-11-15", Bucket: 50, Weekday: 6, AvgCount: 10, AvgPercent: 1, SampleCount: 1},
	}
	for _, h := range history {
		require.NoError(t, db.Create(&h).Error)
	}

	reply, err := server.getCanteenBusynessAt(ctx, &pb.GetCanteenBusynessRequest{CanteenId: "MENSA_GARCHING"}, now)
	require.NoError(t, err)
	require.Equal(t, int32(1), reply.Weekday)
	require.Equal(t, float32(75), reply.Current.Percent)
	require.Len(t, reply.TypicalSlots, 3)

	// Bucket 48 uses 14-day half-life EWMA over 2026-11-10 (60%, 7d ago) and 2026-11-03 (40%, 14d ago),
	// excluding the closed day (0%), today (95%), and stale sample (10%).
	w7 := math.Exp(-math.Ln2 * 7.0 / busynessHalfLifeDays)
	w14 := math.Exp(-math.Ln2 * 14.0 / busynessHalfLifeDays)
	expectedTypical := (60.0*w7 + 40.0*w14) / (w7 + w14)
	require.Equal(t, int32(12), reply.TypicalSlots[0].Hour)
	require.Equal(t, int32(0), reply.TypicalSlots[0].Minute)
	require.InDelta(t, expectedTypical, reply.TypicalSlots[0].TypicalPercent, 0.01)
	require.Greater(t, reply.TypicalSlots[0].TypicalPercent, 50.0, "more recent week should outweigh older week")
	require.Equal(t, int32(2), reply.TypicalSlots[0].SampleDays)

	// Live 75% vs typical EWMA.
	require.True(t, reply.HasTypicalComparison)
	require.InDelta(t, 75.0-expectedTypical, reply.VsTypicalPercent, 0.01)

	// Best upcoming lunch slot should be 13:15 (35%).
	require.NotNil(t, reply.BestUpcomingSlot)
	require.Equal(t, int32(13), reply.BestUpcomingSlot.Hour)
	require.Equal(t, int32(15), reply.BestUpcomingSlot.Minute)
	require.InDelta(t, 35.0, reply.BestUpcomingSlot.TypicalPercent, 0.01)

	// Saturday is selected by Berlin time (still Friday in UTC), Sunday explicitly.
	saturday := time.Date(2026, time.November, 20, 23, 5, 0, 0, time.UTC)
	sunday := int32(6)
	for _, tc := range []struct {
		at      time.Time
		request *int32
		want    int32
	}{
		{saturday, nil, 5},
		{now, &sunday, 6},
	} {
		weekend, err := server.getCanteenBusynessAt(ctx, &pb.GetCanteenBusynessRequest{CanteenId: "mensa-garching", Weekday: tc.request}, tc.at)
		require.NoError(t, err)
		require.Equal(t, tc.want, weekend.Weekday)
		require.Equal(t, reply.Current, weekend.Current)
		require.Empty(t, weekend.TypicalSlots)
		require.False(t, weekend.HasTypicalComparison)
		require.Nil(t, weekend.BestUpcomingSlot)
	}

	// A weekday curve can still be requested on a weekend.
	tuesday := int32(1)
	weekday, err := server.getCanteenBusynessAt(ctx, &pb.GetCanteenBusynessRequest{CanteenId: "mensa-garching", Weekday: &tuesday}, saturday)
	require.NoError(t, err)
	require.NotEmpty(t, weekday.TypicalSlots)

	// Invalid weekday rejected.
	badDay := int32(7)
	_, err = server.getCanteenBusynessAt(ctx, &pb.GetCanteenBusynessRequest{CanteenId: "mensa-garching", Weekday: &badDay}, now)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}
