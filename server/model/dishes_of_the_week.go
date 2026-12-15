package model

import "github.com/guregu/null"

type DishesOfTheWeek struct {
	DishesOfTheWeek   int64       `gorm:"primary_key;autoIncrement;column:dishesOfTheWeek;type:int;not null;" json:"dishesOfTheWeek"`
	Year              int32       `gorm:"column:year;type:int;not null;" json:"year"`
	Week              int32       `gorm:"column:week;type:int;not null;" json:"week"`
	Day               int32       `gorm:"column:day;type:int;not null;" json:"day"`
	DishID            int64       `gorm:"column:dishID;foreignKey:dish;type:int;not null;index:dishes_of_the_week_dish_dish_fk;" json:"dishID"`
	Labels            null.String `gorm:"column:labels;type:varchar(255);" json:"labels"`
	PriceStudentCents null.Int    `gorm:"column:price_student_cents;type:int;" json:"price_student_cents"`
}
