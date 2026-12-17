package cron

import (
	"context"
	"os"
	"testing"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron/student_club_parsers"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/stretchr/testify/require"
)

func TestCronService_saveStudentCouncils(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	service := New(db)

	var job model.Crontab
	require.NoError(t, db.WithContext(ctx).First(&job, "type = ?", StudentCouncilType).Error)
	require.EqualValues(t, 86400, job.Interval)

	for _, tc := range []struct {
		language     pb.Language
		fixture      string
		councilCount int64
	}{
		{language: pb.Language_German, fixture: "sv_studentcouncils_de_12-26.html", councilCount: 23},
		{language: pb.Language_English, fixture: "sv_studentcouncils_en_12-26.html", councilCount: 22},
	} {
		f, err := os.Open("student_club_parsers/" + tc.fixture)
		require.NoError(t, err)
		councils, collections, err := student_club_parsers.ParseStudentCouncils(f)
		require.NoError(t, f.Close())
		require.NoError(t, err)

		// re-running replaces the previous import instead of failing on the unique index
		for range 2 {
			require.NoError(t, service.saveStudentCouncils(tc.language, councils, collections))
		}
		var councilCount, collectionCount int64
		require.NoError(t, db.Model(&model.StudentCouncil{}).Where("language = ?", tc.language.String()).Count(&councilCount).Error)
		require.NoError(t, db.Model(&model.StudentCouncilCollection{}).Where("language = ?", tc.language.String()).Count(&collectionCount).Error)
		require.Equal(t, tc.councilCount, councilCount)
		require.EqualValues(t, 8, collectionCount)

		var unlinked int64
		require.NoError(t, db.Model(&model.StudentCouncil{}).
			Where("language = ? AND (image_id IS NULL OR student_council_collection_id NOT IN (SELECT id FROM student_council_collections))", tc.language.String()).
			Count(&unlinked).Error)
		require.Zero(t, unlinked)
	}

	// images are shared between languages and stored for the file download job
	var files []model.File
	require.NoError(t, db.Where("path = ?", StudentCouncilImageDirectory).Find(&files).Error)
	require.NotEmpty(t, files)
	for _, file := range files {
		require.True(t, file.URL.Valid)
		require.False(t, file.Downloaded.Bool)
	}
	var germanOnly int64
	require.NoError(t, db.Model(&model.StudentCouncil{}).Where("name = ?", "Student Council Weihenstephan (SCW)").Count(&germanOnly).Error)
	require.EqualValues(t, 1, germanOnly)
}
