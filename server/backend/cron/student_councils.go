package cron

import (
	"io"

	pb "github.com/TUM-Dev/Campus-Backend/server/api/tumdev"
	"github.com/TUM-Dev/Campus-Backend/server/backend/cron/student_club_parsers"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/guregu/null"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const (
	StudentCouncilImageDirectory = "student_council/"
)

func (c *CronService) studentCouncilCron(language pb.Language) error {
	body, err := student_club_parsers.DownloadHtml(svCouncilUrl(language))
	if err != nil {
		return err
	}
	defer func(Body io.ReadCloser) {
		if err := Body.Close(); err != nil {
			log.WithError(err).Error("Error while closing body")
		}
	}(body)
	scrapedCouncils, scrapedCollections, err := student_club_parsers.ParseStudentCouncils(body)
	if err != nil {
		log.WithError(err).WithField("language", language).Error("error while parsing student councils")
		return err
	}
	log.WithField("language", language).
		WithField("scrapedCouncilsCnt", len(scrapedCouncils)).
		WithField("scrapedCollectionsCnt", len(scrapedCollections)).
		Info("Scraped student councils")
	return c.saveStudentCouncils(language, scrapedCouncils, scrapedCollections)
}

// saveStudentCouncils replaces all student councils of a language with the scraped ones
func (c *CronService) saveStudentCouncils(language pb.Language, scrapedCouncils []student_club_parsers.SVStudentCouncil, scrapedCollections []student_club_parsers.SVStudentCouncilCollection) error {
	if err := c.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Unscoped().Where("language = ?", language.String()).Delete(&model.StudentCouncil{}).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().Where("language = ?", language.String()).Delete(&model.StudentCouncilCollection{}).Error; err != nil {
			return err
		}
		nameToCollectionID := make(map[string]uint)
		for _, scrapedCollection := range scrapedCollections {
			collection := model.StudentCouncilCollection{
				Name:     scrapedCollection.Name,
				Language: language.String(),
			}
			if err := tx.Create(&collection).Error; err != nil {
				return err
			}
			nameToCollectionID[collection.Name] = collection.ID
		}
		for _, scrapedCouncil := range scrapedCouncils {
			council := model.StudentCouncil{
				Language:                   language.String(),
				Name:                       scrapedCouncil.Name,
				Description:                scrapedCouncil.Description,
				LinkUrl:                    scrapedCouncil.LinkUrl,
				StudentCouncilCollectionID: nameToCollectionID[scrapedCouncil.Collection],
			}
			if scrapedCouncil.ImageUrl.Valid {
				file, err := saveImageTo(tx, scrapedCouncil.ImageUrl.String, StudentCouncilImageDirectory)
				if err != nil {
					return err
				}
				council.ImageID = null.IntFrom(file.File)
			}
			if err := tx.Omit("Image", "StudentCouncilCollection").Create(&council).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		log.WithError(err).WithField("language", language).Error("error while saving student councils")
		return err
	}
	return nil
}

func svCouncilUrl(language pb.Language) string {
	if language == pb.Language_English {
		return "https://www.sv.tum.de/en/sv/tum-student-council/student-bodies/"
	}
	return "https://www.sv.tum.de/sv/fachschaftenrat/fachschaften/"
}
