package backend

import (
	"context"
	"slices"
	"strconv"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type studentGroupLinks struct {
	index   *model.DirectoryLinkIndex
	sources map[uint64][]string
}

func (l *studentGroupLinks) clubID(kind, name string, linkURL null.String) (uint64, bool) {
	if l == nil {
		return 0, false
	}
	return l.index.ClubID(kind, name, linkURL)
}

func (l *studentGroupLinks) sourceIDs(clubID uint64) []string {
	if l == nil {
		return nil
	}
	ids := l.sources[clubID]
	if len(ids) == 0 {
		return nil
	}
	return slices.Clone(ids)
}

func (s *CampusServer) loadStudentGroupLinks(ctx context.Context, lang pb.Language) (*studentGroupLinks, error) {
	var links []model.ClubDirectoryLink
	if err := s.db.WithContext(ctx).Find(&links).Error; err != nil {
		log.WithError(err).Error("Error while querying club directory links")
		return nil, status.Error(codes.Internal, "could not query the student groups. Please retry later")
	}
	result := &studentGroupLinks{
		index:   model.NewDirectoryLinkIndex(links),
		sources: make(map[uint64][]string),
	}
	if len(links) == 0 {
		return result, nil
	}
	seen := make(map[uint64]struct{}, len(links))
	clubIDs := make([]uint64, 0, len(links))
	for _, link := range links {
		if _, ok := seen[link.ClubID]; !ok {
			seen[link.ClubID] = struct{}{}
			clubIDs = append(clubIDs, link.ClubID)
		}
	}
	var clubSources []model.ClubNewsSource
	if err := s.db.WithContext(ctx).
		Where("club_id IN ?", clubIDs).
		Where("source_id IN (?)", preferredFeedIDs(s.db, lang.String(), 0)).
		Order("source_id ASC").
		Find(&clubSources).Error; err != nil {
		log.WithError(err).Error("Error while querying club news sources")
		return nil, status.Error(codes.Internal, "could not query the student groups. Please retry later")
	}
	for _, cs := range clubSources {
		result.sources[cs.ClubID] = append(result.sources[cs.ClubID], strconv.FormatInt(cs.SourceID, 10))
	}
	return result, nil
}

func (s *CampusServer) ListStudentGroup(ctx context.Context, req *pb.ListStudentGroupRequest) (*pb.ListStudentGroupReply, error) {
	lang := req.GetLanguage()
	links, err := s.loadStudentGroupLinks(ctx, lang)
	if err != nil {
		return nil, err
	}
	clubs, err := s.getStudentClubCollections(ctx, lang, links)
	if err != nil {
		return nil, err
	}
	councils, err := s.getStudentCouncilCollections(ctx, lang, links)
	if err != nil {
		return nil, err
	}
	return &pb.ListStudentGroupReply{StudentClubs: clubs, StudentCouncils: councils}, nil
}

func (s *CampusServer) getStudentCouncilCollections(ctx context.Context, lang pb.Language, links *studentGroupLinks) ([]*pb.StudentCouncilCollection, error) {
	var dbCouncils []model.StudentCouncil
	if err := s.db.WithContext(ctx).
		Where(&model.StudentCouncil{Language: lang.String()}).
		Where(&model.StudentCouncilCollection{Language: lang.String()}).
		Joins("Image").
		Joins("StudentCouncilCollection").
		Order("student_councils.id ASC").
		Find(&dbCouncils).Error; err != nil {
		log.WithError(err).Error("Error while querying student councils")
		return nil, status.Error(codes.Internal, "could not query the student councils. Please retry later")
	}

	var dbCollections []model.StudentCouncilCollection
	if err := s.db.WithContext(ctx).
		Where(&model.StudentCouncilCollection{Language: lang.String()}).
		Order("id ASC").
		Find(&dbCollections).Error; err != nil {
		log.WithError(err).Error("Error while querying student council collections")
		return nil, status.Error(codes.Internal, "could not query the student council collections. Please retry later")
	}

	// map from the db to the response
	collections := make([]*pb.StudentCouncilCollection, 0, len(dbCollections))
	byID := make(map[uint]*pb.StudentCouncilCollection, len(dbCollections))
	for _, dbCollection := range dbCollections {
		collection := &pb.StudentCouncilCollection{
			Title:                dbCollection.Name,
			Description:          dbCollection.Description,
			Councils:             make([]*pb.StudentCouncil, 0),
			UnstableCollectionId: uint64(dbCollection.ID),
		}
		collections = append(collections, collection)
		byID[dbCollection.ID] = collection
	}
	for _, dbCouncil := range dbCouncils {
		collection, ok := byID[dbCouncil.StudentCouncilCollectionID]
		if !ok {
			continue
		}
		resCouncil := &pb.StudentCouncil{
			Name:        dbCouncil.Name,
			Description: dbCouncil.Description.Ptr(),
			LinkUrl:     dbCouncil.LinkUrl.Ptr(),
		}
		if dbCouncil.Image != nil {
			cov := dbCouncil.Image.FullExternalUrl()
			resCouncil.CoverUrl = &cov
		}
		if clubID, ok := links.clubID(model.DirectoryKindCouncil, dbCouncil.Name, dbCouncil.LinkUrl); ok {
			resCouncil.ClubId = &clubID
			if sourceIDs := links.sourceIDs(clubID); len(sourceIDs) > 0 {
				resCouncil.LinkedSourceIds = sourceIDs
			}
		}
		collection.Councils = append(collection.Councils, resCouncil)
	}
	return collections, nil
}
