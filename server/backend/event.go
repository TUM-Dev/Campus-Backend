package backend

import (
	"context"
	"strconv"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (s *CampusServer) ListEventSources(ctx context.Context, req *pb.ListEventSourcesRequest) (*pb.ListEventSourcesReply, error) {
	if err := s.checkDevice(ctx); err != nil {
		return nil, err
	}

	if req == nil {
		req = &pb.ListEventSourcesRequest{}
	}
	language, err := feedLanguage(req.Language)
	if err != nil {
		return nil, err
	}
	query := s.db.WithContext(ctx).Joins("File").
		Where("news_sources.archived = ?", false).
		Where(`news_sources.events_only OR EXISTS (
            SELECT 1 FROM events WHERE events.source_id = news_sources.source AND events.published
        )`)
	if language != "" {
		query = query.Where("news_sources.source IN (?)", preferredFeedIDs(s.db, language, 0))
	}
	var sources []model.NewsSource
	if err := query.Order("news_sources.source").Find(&sources).Error; err != nil {
		log.WithError(err).Error("listing event sources")
		return nil, status.Error(codes.Internal, "could not list event sources")
	}
	sourceIDs := make([]int64, 0, len(sources))
	for _, source := range sources {
		sourceIDs = append(sourceIDs, source.Source)
	}
	clubBySource, err := s.clubIDsBySource(ctx, sourceIDs)
	if err != nil {
		log.WithError(err).Error("loading club links for event sources")
		return nil, status.Error(codes.Internal, "could not list event sources")
	}
	reply := &pb.ListEventSourcesReply{Sources: make([]*pb.NewsSource, 0, len(sources))}
	for _, source := range sources {
		item := &pb.NewsSource{
			Source: strconv.FormatInt(source.Source, 10), Title: source.Title, IconUrl: source.File.FullExternalUrl(),
		}
		if clubID := clubBySource[source.Source]; clubID > 0 {
			item.ClubId = &clubID
		}
		reply.Sources = append(reply.Sources, item)
	}
	return reply, nil
}

func (s *CampusServer) ListEvents(ctx context.Context, req *pb.ListEventsRequest) (*pb.ListEventsReply, error) {
	if err := s.checkDevice(ctx); err != nil {
		return nil, err
	}

	if req == nil {
		req = &pb.ListEventsRequest{}
	}
	language, err := feedLanguage(req.Language)
	if err != nil {
		return nil, err
	}

	var from time.Time
	if ts := req.GetFrom(); ts != nil {
		if !ts.IsValid() || ts.AsTime().Year() < 1000 {
			return nil, status.Error(codes.InvalidArgument, "invalid from timestamp")
		}
		from = ts.AsTime()
	} else {
		berlin, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			log.WithError(err).Error("loading Berlin time zone")
			return nil, status.Error(codes.Internal, "could not list events")
		}
		year, month, day := time.Now().In(berlin).Date()
		from = time.Date(year, month, day, 0, 0, 0, 0, berlin)
	}

	query := s.db.WithContext(ctx).Joins("Source").Joins("File").
		Where("events.published = ?", true).
		Where("(events.source_id IS NULL OR Source.archived = ?)", false).
		Where("(events.starts_at >= ? OR events.ends_at > ?)", from, from)
	if language != "" && req.SourceId == nil {
		query = query.Where("(events.source_id IS NULL OR events.source_id IN (?))", preferredFeedIDs(s.db, language, 0))
	}
	if until := req.GetUntil(); until != nil {
		if !until.IsValid() || !until.AsTime().After(from) {
			return nil, status.Error(codes.InvalidArgument, "until must be after from")
		}
		query = query.Where("events.starts_at < ?", until.AsTime())
	}

	if req.SourceId != nil {
		id, err := strconv.ParseInt(req.GetSourceId(), 10, 32)
		if err != nil || id <= 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid event source ID")
		}
		query = query.Where("events.source_id = ?", id)
	}
	if req.ClubId != nil {
		clubID := req.GetClubId()
		if clubID == 0 {
			return nil, status.Error(codes.InvalidArgument, "invalid club ID")
		}
		clubSources := s.db.Table("club_news_sources").Select("source_id").Where("club_id = ?", clubID)
		query = query.Where("(events.club_id = ? OR events.source_id IN (?))", clubID, clubSources)
	}

	var events []model.Event
	if err := query.Order("events.starts_at, events.id").Find(&events).Error; err != nil {
		log.WithError(err).Error("listing events")
		return nil, status.Error(codes.Internal, "could not list events")
	}

	seenSources := make(map[int64]struct{})
	sourceIDs := make([]int64, 0)
	for _, event := range events {
		if !event.ClubID.Valid && event.SourceID.Valid {
			if _, seen := seenSources[event.SourceID.Int64]; !seen {
				seenSources[event.SourceID.Int64] = struct{}{}
				sourceIDs = append(sourceIDs, event.SourceID.Int64)
			}
		}
	}
	clubBySource, err := s.clubIDsBySource(ctx, sourceIDs)
	if err != nil {
		log.WithError(err).Error("loading club links for events")
		return nil, status.Error(codes.Internal, "could not list events")
	}

	reply := &pb.ListEventsReply{Events: make([]*pb.Event, 0, len(events))}
	for _, event := range events {
		preferred, fallback := event.Texts()
		if language == model.FeedEnglish {
			preferred, fallback = fallback, preferred
		}
		text := preferred.WithFallback(fallback)
		item := &pb.Event{
			Id:          event.ID,
			Title:       text.Title,
			Description: text.Description,
			StartsAt:    timestamppb.New(event.StartsAt),
			DateOnly:    event.DateOnly,
			Location:    text.Location,
			Organizer:   text.Organizer,
			Link:        text.Link,
		}
		if event.EndsAt.Valid {
			item.EndsAt = timestamppb.New(event.EndsAt.Time)
		}
		if event.Latitude.Valid && event.Longitude.Valid {
			item.Coordinate = &pb.Coordinate{Latitude: event.Latitude.Float64, Longitude: event.Longitude.Float64}
		}
		if event.Source != nil {
			item.SourceId = strconv.FormatInt(event.Source.Source, 10)
			item.SourceTitle = event.Source.Title
		}
		if event.File != nil {
			item.ImageUrl = event.File.FullExternalUrl()
			if thumbnail := event.Thumbnail(); thumbnail != nil {
				item.ThumbnailUrl = thumbnail.FullExternalUrl()
				item.ImageAuthor = event.ImageAuthor.String
			}
		}
		if event.ClubID.Valid && event.ClubID.Int64 > 0 {
			clubID := uint64(event.ClubID.Int64)
			item.ClubId = &clubID
		} else if event.SourceID.Valid {
			if clubID := clubBySource[event.SourceID.Int64]; clubID > 0 {
				item.ClubId = &clubID
			}
		}
		reply.Events = append(reply.Events, item)
	}
	return reply, nil
}
