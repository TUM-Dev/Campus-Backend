package backend

import (
	"context"
	"errors"
	"fmt"
	"time"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	log "github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"
)

type cachedNewsSource struct {
	model.NewsSource
	ClubID uint64
}

func (s *CampusServer) clubIDsBySource(ctx context.Context, ids []int64) (map[int64]uint64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var links []model.ClubNewsSource
	if err := s.db.WithContext(ctx).
		Select("club_id", "source_id").
		Where("source_id IN ?", ids).
		Find(&links).Error; err != nil {
		return nil, err
	}
	result := make(map[int64]uint64, len(links))
	for _, link := range links {
		result[link.SourceID] = link.ClubID
	}
	return result, nil
}

func (s *CampusServer) ListNewsSources(ctx context.Context, req *pb.ListNewsSourcesRequest) (*pb.ListNewsSourcesReply, error) {
	if err := s.checkDevice(ctx); err != nil {
		return nil, err
	}

	if req == nil {
		req = &pb.ListNewsSourcesRequest{}
	}
	language, err := feedLanguage(req.Language)
	if err != nil {
		return nil, err
	}
	sources, err := s.getNewsSources(ctx, language)
	if err != nil {
		return nil, status.Error(codes.Internal, "could not ListNewsSources")
	}

	var resp []*pb.NewsSource
	for _, source := range sources {
		item := &pb.NewsSource{
			Source:  fmt.Sprintf("%d", source.Source),
			Title:   source.Title,
			IconUrl: source.File.FullExternalUrl(),
		}
		if source.ClubID > 0 {
			clubID := source.ClubID
			item.ClubId = &clubID
		}
		resp = append(resp, item)
	}
	return &pb.ListNewsSourcesReply{Sources: resp}, nil
}

const CacheKeyAllNewsSources = "all_news_sources"

func (s *CampusServer) getNewsSources(ctx context.Context, language string) ([]cachedNewsSource, error) {
	version, err := s.newsCacheVersion(ctx)
	if err != nil {
		return nil, err
	}
	cacheKey := fmt.Sprintf("%d_%s_%s", version, CacheKeyAllNewsSources, language)
	if newsSources, ok := s.newsSourceCache.Get(cacheKey); ok {
		return newsSources, nil
	}
	var sources []model.NewsSource
	query := s.db.WithContext(ctx).Joins("File").Where("events_only = ? AND archived = ?", false, false)
	if language != "" {
		query = query.Where("news_sources.source IN (?)", preferredFeedIDs(s.db, language, 0))
	}
	if err := query.Find(&sources).Error; err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(sources))
	for _, source := range sources {
		ids = append(ids, source.Source)
	}
	clubBySource, err := s.clubIDsBySource(ctx, ids)
	if err != nil {
		return nil, err
	}
	cached := make([]cachedNewsSource, 0, len(sources))
	for _, source := range sources {
		cached = append(cached, cachedNewsSource{
			NewsSource: source,
			ClubID:     clubBySource[source.Source],
		})
	}
	s.newsSourceCache.Add(cacheKey, cached)
	return cached, nil
}

func (s *CampusServer) newsCacheVersion(ctx context.Context) (uint64, error) {
	var version model.NewsCacheVersion
	if err := s.db.WithContext(ctx).Select("version").Where("id = ?", 1).Take(&version).Error; err != nil {
		log.WithError(err).Error("could not load news cache version")
		return 0, err
	}
	return version.Version, nil
}

func (s *CampusServer) ListNews(ctx context.Context, req *pb.ListNewsRequest) (*pb.ListNewsReply, error) {
	if err := s.checkDevice(ctx); err != nil {
		return nil, err
	}

	language, err := feedLanguage(req.Language)
	if err != nil {
		return nil, err
	}
	newsEntries, err := s.getNews(ctx, req.NewsSource, req.LastNewsId, req.OldestDateAt.AsTime(), language)
	if err != nil {
		return nil, status.Error(codes.Internal, "could not ListNews")
	}

	var resp []*pb.News
	for _, item := range newsEntries {
		imgUrl := ""
		if item.File != nil {
			imgUrl = item.File.FullExternalUrl()
		}
		resp = append(resp, &pb.News{
			Id:            item.News,
			Title:         item.Title,
			Text:          item.Description,
			Link:          item.Link,
			ImageUrl:      imgUrl,
			SourceId:      fmt.Sprintf("%d", item.NewsSource.Source),
			SourceTitle:   item.NewsSource.Title,
			SourceIconUrl: item.NewsSource.File.FullExternalUrl(),
			Created:       timestamppb.New(item.Created),
			Date:          timestamppb.New(item.Date),
		})
	}
	return &pb.ListNewsReply{News: resp}, nil
}

func (s *CampusServer) getNews(ctx context.Context, sourceID int32, lastNewsID int32, oldestDateAt time.Time, language string) ([]model.News, error) {
	version, err := s.newsCacheVersion(ctx)
	if err != nil {
		return nil, err
	}
	cacheKey := fmt.Sprintf("%d_%d_%d_%d_%s", version, sourceID, oldestDateAt.UnixNano(), lastNewsID, language)

	if news, ok := s.newsCache.Get(cacheKey); ok {
		return news, nil
	}

	var news []model.News
	tx := s.db.WithContext(ctx).
		Joins("File").
		Joins("NewsSource").
		Joins("NewsSource.File").
		Where("NewsSource.events_only = ? AND NewsSource.archived = ?", false, false)
	if language != "" {
		tx = tx.Where("news.src IN (?)", preferredFeedIDs(s.db, language, sourceID))
	} else if sourceID != 0 {
		tx = tx.Where("src = ?", sourceID)
	}
	if oldestDateAt.Unix() != 0 {
		tx = tx.Where("date > ?", oldestDateAt)
	}
	if lastNewsID != 0 {
		tx = tx.Where("news > ?", lastNewsID)
	}
	if err := tx.Find(&news).Error; err != nil {
		return nil, err
	}
	if len(news) > 0 {
		s.newsCache.Add(cacheKey, news)
	}
	return news, nil
}

func (s *CampusServer) ListNewsAlerts(ctx context.Context, req *pb.ListNewsAlertsRequest) (*pb.ListNewsAlertsReply, error) {
	if err := s.checkDevice(ctx); err != nil {
		return nil, err
	}

	var res []*model.NewsAlert
	tx := s.db.WithContext(ctx).
		Joins("File").
		Where("news_alerts.to >= NOW()")
	if req.LastNewsAlertId != 0 {
		tx = tx.Where("news_alerts.news_alert > ?", req.LastNewsAlertId)
	}
	if err := tx.Find(&res).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, status.Error(codes.NotFound, "no news alerts")
	} else if err != nil {
		log.WithError(err).Error("could not ListNewsAlerts")
		return nil, status.Error(codes.Internal, "could not ListNewsAlerts")
	}

	var alerts []*pb.NewsAlert
	for _, alert := range res {
		alerts = append(alerts, &pb.NewsAlert{
			ImageUrl: alert.File.FullExternalUrl(),
			Link:     alert.Link.String,
			Created:  timestamppb.New(alert.Created),
			From:     timestamppb.New(alert.From),
			To:       timestamppb.New(alert.To),
		})
	}
	return &pb.ListNewsAlertsReply{Alerts: alerts}, nil
}
