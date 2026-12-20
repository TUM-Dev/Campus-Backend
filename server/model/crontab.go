package model

import (
	"github.com/guregu/null"
)

// Crontab struct is a row record of the crontab table in the tca database
type Crontab struct {
	Cron     int64       `gorm:"primary_key;autoIncrement;column:cron;type:int;" json:"cron"`
	Interval int32       `gorm:"column:interval;type:int;default:7200;not null" json:"interval"`
	LastRun  int32       `gorm:"column:lastRun;type:int;default:0;not null" json:"last_run"`
	Type     null.String `gorm:"column:type;type:enum ('news','mensa','ticketsale','fileDownload','canteenHeadCount','iosNotifications','iosActivityReset','newExamResultsHook','movie','feedbackEmail','dishNameDownload','scrapeStudentClubs','tumonlineStatus','dailyDishDigest','scrapeStudentCouncils','moderationDigest');" json:"type"`
	ID       null.Int    `gorm:"column:id;type:int;" json:"id"`
	// LastFinished, LastResult and LastSuccess record the outcome of the latest finished run as Unix seconds,
	// so it survives restarts and covers runs started by other replicas.
	LastFinished null.Int    `gorm:"column:last_finished;type:bigint" json:"last_finished"`
	LastResult   null.String `gorm:"column:last_result;type:enum('succeeded','failed')" json:"last_result"`
	LastSuccess  null.Int    `gorm:"column:last_success;type:bigint" json:"last_success"`
	// LastError is the error of the latest run if it failed, truncated to 500 bytes.
	LastError null.String `gorm:"column:last_error;type:varchar(500)" json:"last_error"`
}

// TableName sets the insert table name for this struct type
func (n *Crontab) TableName() string {
	return "crontab"
}
