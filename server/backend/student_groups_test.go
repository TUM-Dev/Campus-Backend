package backend

import (
	"context"
	"fmt"
	"testing"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCampusServer_ListStudentGroup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)
	exampleClubs := genExampleClubData(db, t)
	exampleCouncils := genExampleCouncilData(db, t)
	server := CampusServer{db: db}
	language := pb.Language_German
	response, err := server.ListStudentGroup(ctx, &pb.ListStudentGroupRequest{Language: &language})
	require.NoError(t, err)
	urlClub0 := exampleClubs[0].Image.FullExternalUrl()
	urlCouncil0 := exampleCouncils[0].Image.FullExternalUrl()
	expectedResp := &pb.ListStudentGroupReply{
		StudentCouncils: []*pb.StudentCouncilCollection{
			{
				UnstableCollectionId: uint64(exampleCouncils[0].StudentCouncilCollection.ID),
				Title:                exampleCouncils[0].StudentCouncilCollection.Name,
				Description:          exampleCouncils[0].StudentCouncilCollection.Description,
				Councils: []*pb.StudentCouncil{
					{
						Name:        exampleCouncils[0].Name,
						Description: exampleCouncils[0].Description.Ptr(),
						LinkUrl:     exampleCouncils[0].LinkUrl.Ptr(),
						CoverUrl:    &urlCouncil0,
					},
					{
						Name: exampleCouncils[1].Name,
					},
				},
			},
			{
				UnstableCollectionId: uint64(exampleCouncils[2].StudentCouncilCollection.ID),
				Title:                exampleCouncils[2].StudentCouncilCollection.Name,
				Description:          exampleCouncils[2].StudentCouncilCollection.Description,
				Councils: []*pb.StudentCouncil{
					{
						Name: exampleCouncils[2].Name,
					},
				},
			},
		},
		StudentClubs: []*pb.StudentClubCollection{
			{
				UnstableCollectionId: uint64(exampleClubs[0].StudentClubCollection.ID),
				Title:                exampleClubs[0].StudentClubCollection.Name,
				Description:          exampleClubs[0].StudentClubCollection.Description,
				Clubs: []*pb.StudentClub{
					{
						Name:        exampleClubs[0].Name,
						Description: exampleClubs[0].Description.Ptr(),
						LinkUrl:     exampleClubs[0].LinkUrl.Ptr(),
						CoverUrl:    &urlClub0,
					},
					{
						Name: exampleClubs[1].Name,
					},
				},
			},
			{
				UnstableCollectionId: uint64(exampleClubs[2].StudentClubCollection.ID),
				Title:                exampleClubs[2].StudentClubCollection.Name,
				Description:          exampleClubs[2].StudentClubCollection.Description,
				Clubs: []*pb.StudentClub{
					{
						Name: exampleClubs[2].Name,
					},
				},
			},
		},
	}
	require.Equal(t, expectedResp, response)
}

func genExampleCouncilData(db *gorm.DB, t *testing.T) []*model.StudentCouncil {
	col1 := model.StudentCouncilCollection{
		Name:        "col1",
		Language:    pb.Language_German.String(),
		Description: "Awesome council col",
	}
	err := db.Create(&col1).Error
	require.NoError(t, err)
	col2 := model.StudentCouncilCollection{
		Name:        "col2",
		Description: "Terrible council col",
		Language:    pb.Language_German.String(),
	}
	err = db.Create(&col2).Error
	require.NoError(t, err)
	file1 := &model.File{
		File:       2,
		Name:       fmt.Sprintf("src_%d.png", 1),
		Path:       "council/",
		Downloads:  1,
		URL:        null.String{},
		Downloaded: null.BoolFrom(true),
	}
	err = db.Create(file1).Error
	require.NoError(t, err)
	council1 := &model.StudentCouncil{
		Name:                       "Student Council 1",
		Language:                   pb.Language_German.String(),
		Description:                null.StringFrom("With Description"),
		LinkUrl:                    null.StringFrom("https://example.com"),
		ImageID:                    null.IntFrom(file1.File),
		Image:                      file1,
		ImageCaption:               null.StringFrom("source: idk, something"),
		StudentCouncilCollectionID: col1.ID,
		StudentCouncilCollection:   col1,
	}
	err = db.Create(council1).Error
	require.NoError(t, err)
	council2 := &model.StudentCouncil{
		Name:                       "Student Council 2",
		Language:                   pb.Language_German.String(),
		StudentCouncilCollectionID: col1.ID,
		StudentCouncilCollection:   col1,
	}
	err = db.Create(council2).Error
	require.NoError(t, err)
	council3 := &model.StudentCouncil{
		Name:                       "Student Council 3",
		Language:                   pb.Language_German.String(),
		StudentCouncilCollectionID: col2.ID,
		StudentCouncilCollection:   col2,
	}
	err = db.Create(council3).Error
	require.NoError(t, err)
	// same link in another language must not collide and must be filtered out
	colEn := model.StudentCouncilCollection{
		Name:     "col en",
		Language: pb.Language_English.String(),
	}
	require.NoError(t, db.Create(&colEn).Error)
	councilEn := &model.StudentCouncil{
		Name:                       "Student Council 1 (en)",
		Language:                   pb.Language_English.String(),
		LinkUrl:                    null.StringFrom("https://example.com"),
		StudentCouncilCollectionID: colEn.ID,
	}
	require.NoError(t, db.Create(councilEn).Error)
	return []*model.StudentCouncil{council1, council2, council3}
}

func TestCampusServer_ListStudentGroupLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := utils.SetupTestContainer(ctx, t)

	clubURL := model.ClubAccount{Name: "TUM Dev"}
	clubName := model.ClubAccount{Name: "Robotics Club"}
	clubCouncil := model.ClubAccount{Name: "MPIC Council"}
	clubUnlinked := model.ClubAccount{Name: "Unlinked Club"}
	require.NoError(t, db.Create(&[]*model.ClubAccount{&clubURL, &clubName, &clubCouncil, &clubUnlinked}).Error)

	icon := model.File{Name: "icon.png", Path: "news/sources/", Downloaded: null.BoolFrom(true)}
	require.NoError(t, db.Create(&icon).Error)
	feedDE := model.NewsSource{Title: "TUM Dev DE", FileID: icon.File, Language: model.FeedGerman, FeedGroup: null.StringFrom("tum-dev")}
	feedEN := model.NewsSource{Title: "TUM Dev EN", FileID: icon.File, Language: model.FeedEnglish, FeedGroup: null.StringFrom("tum-dev")}
	feedMixed := model.NewsSource{Title: "TUM Dev Events", FileID: icon.File, Language: model.FeedMixed, EventsOnly: true}
	councilFeed := model.NewsSource{Title: "MPIC Feed", FileID: icon.File, Language: model.FeedMixed}
	require.NoError(t, db.Omit("File").Create(&[]*model.NewsSource{&feedDE, &feedEN, &feedMixed, &councilFeed}).Error)
	require.NoError(t, db.Create(&[]model.ClubNewsSource{
		{ClubID: clubURL.ID, SourceID: feedDE.Source},
		{ClubID: clubURL.ID, SourceID: feedEN.Source},
		{ClubID: clubURL.ID, SourceID: feedMixed.Source},
		{ClubID: clubCouncil.ID, SourceID: councilFeed.Source},
	}).Error)

	require.NoError(t, db.Create(&[]model.ClubDirectoryLink{
		{ClubID: clubURL.ID, DirectoryKind: model.DirectoryKindClub, MatchType: model.DirectoryMatchURL, MatchKey: "https://tum.dev", DisplayName: "TUM Dev"},
		{ClubID: clubName.ID, DirectoryKind: model.DirectoryKindClub, MatchType: model.DirectoryMatchName, MatchKey: "robotics club", DisplayName: "Robotics Club"},
		{ClubID: clubCouncil.ID, DirectoryKind: model.DirectoryKindCouncil, MatchType: model.DirectoryMatchURL, MatchKey: "https://mpic.fs.tum.de", DisplayName: "MPIC"},
	}).Error)

	seedScraped := func() {
		clubColDE := model.StudentClubCollection{Name: "Tech", Language: model.FeedGerman}
		clubColEN := model.StudentClubCollection{Name: "Tech", Language: model.FeedEnglish}
		councilColA := model.StudentCouncilCollection{Name: "CIT", Language: model.FeedGerman}
		councilColB := model.StudentCouncilCollection{Name: "NAT", Language: model.FeedGerman}
		require.NoError(t, db.Create(&[]*model.StudentClubCollection{&clubColDE, &clubColEN}).Error)
		require.NoError(t, db.Create(&[]*model.StudentCouncilCollection{&councilColA, &councilColB}).Error)
		require.NoError(t, db.Create(&[]model.StudentClub{
			{Name: "TUM Dev", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://TUM.Dev/"), StudentClubCollectionID: clubColDE.ID},
			{Name: "TUM Dev", Language: model.FeedEnglish, LinkUrl: null.StringFrom("https://tum.dev/#top"), StudentClubCollectionID: clubColEN.ID},
			// Name-linked club keeps matching even after sv.tum.de adds a URL.
			{Name: "Robotics\u00a0Club\u00ad", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://robotics.example/"), StudentClubCollectionID: clubColDE.ID},
			{Name: "Other Club", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://other.example/"), StudentClubCollectionID: clubColDE.ID},
		}).Error)
		require.NoError(t, db.Create(&[]model.StudentCouncil{
			{Name: "MPIC", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://mpic.fs.tum.de/"), StudentCouncilCollectionID: councilColA.ID},
			{Name: "MPIC", Language: model.FeedGerman, LinkUrl: null.StringFrom("https://mpic.fs.tum.de"), StudentCouncilCollectionID: councilColB.ID},
		}).Error)
	}
	seedScraped()

	// Simulate delete+reinsert scrape refresh: durable links must survive new row IDs.
	require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&model.StudentClub{}).Error)
	require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&model.StudentClubCollection{}).Error)
	require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&model.StudentCouncil{}).Error)
	require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&model.StudentCouncilCollection{}).Error)
	seedScraped()

	server := CampusServer{db: db}
	de := pb.Language_German
	deResp, err := server.ListStudentGroup(ctx, &pb.ListStudentGroupRequest{Language: &de})
	require.NoError(t, err)
	require.Len(t, deResp.StudentClubs, 1)
	clubsByName := make(map[string]*pb.StudentClub)
	for _, c := range deResp.StudentClubs[0].Clubs {
		clubsByName[c.Name] = c
	}
	require.Len(t, clubsByName, 3, "unlinked ClubAccount must not be synthesized")
	require.NotContains(t, clubsByName, "Unlinked Club")

	require.Equal(t, clubURL.ID, clubsByName["TUM Dev"].GetClubId())
	require.Equal(t, []string{fmt.Sprintf("%d", feedDE.Source), fmt.Sprintf("%d", feedMixed.Source)}, clubsByName["TUM Dev"].LinkedSourceIds)
	require.Equal(t, clubName.ID, clubsByName["Robotics\u00a0Club\u00ad"].GetClubId())
	require.Nil(t, clubsByName["Robotics\u00a0Club\u00ad"].LinkedSourceIds)
	require.Nil(t, clubsByName["Other Club"].ClubId)
	require.Nil(t, clubsByName["Other Club"].LinkedSourceIds)

	require.Len(t, deResp.StudentCouncils, 2)
	for _, col := range deResp.StudentCouncils {
		require.Len(t, col.Councils, 1)
		require.Equal(t, clubCouncil.ID, col.Councils[0].GetClubId())
		require.Equal(t, []string{fmt.Sprintf("%d", councilFeed.Source)}, col.Councils[0].LinkedSourceIds)
	}

	en := pb.Language_English
	enResp, err := server.ListStudentGroup(ctx, &pb.ListStudentGroupRequest{Language: &en})
	require.NoError(t, err)
	require.Len(t, enResp.StudentClubs, 1)
	require.Len(t, enResp.StudentClubs[0].Clubs, 1)
	require.Equal(t, clubURL.ID, enResp.StudentClubs[0].Clubs[0].GetClubId())
	require.Equal(t, []string{fmt.Sprintf("%d", feedEN.Source), fmt.Sprintf("%d", feedMixed.Source)}, enResp.StudentClubs[0].Clubs[0].LinkedSourceIds)

	// Deprecated ListStudentClub also includes club linkage.
	legacyResp, err := server.ListStudentClub(ctx, &pb.ListStudentClubRequest{Language: &en})
	require.NoError(t, err)
	require.Equal(t, clubURL.ID, legacyResp.Collections[0].Clubs[0].GetClubId())
	require.Equal(t, []string{fmt.Sprintf("%d", feedEN.Source), fmt.Sprintf("%d", feedMixed.Source)}, legacyResp.Collections[0].Clubs[0].LinkedSourceIds)
}
