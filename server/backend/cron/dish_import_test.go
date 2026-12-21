package cron

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/TUM-Dev/Campus-Backend/server/internal/webfetch"
	"github.com/TUM-Dev/Campus-Backend/server/model"
	"github.com/TUM-Dev/Campus-Backend/server/utils"
	"github.com/guregu/null"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

type dishImportTestTransport func(*http.Request) (*http.Response, error)

func (f dishImportTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func dishImportTestDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	t.Helper()
	conn, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, mock.ExpectationsWereMet()); _ = conn.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}), &gorm.Config{})
	require.NoError(t, err)
	return db, mock
}

func TestStudentPriceCents(t *testing.T) {
	for _, tc := range []struct {
		name, students string
		want           null.Int
	}{
		{"fixed", `{"base_price":3.40}`, null.IntFrom(340)},
		{"fixed with unit", `{"base_price":5,"price_per_unit":0,"unit":"100g"}`, null.IntFrom(500)},
		{"fixed with null rate", `{"base_price":2.55,"price_per_unit":null}`, null.IntFrom(255)},
		{"weight only", `{"base_price":0,"price_per_unit":0.33,"unit":"100g"}`, null.Int{}},
		{"base plus weight", `{"base_price":1,"price_per_unit":0.90,"unit":"100g"}`, null.Int{}},
		{"missing base", `{"price_per_unit":0.9,"unit":"100g"}`, null.Int{}},
		{"missing student price", `null`, null.Int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dish CanteenDish
			require.NoError(t, json.Unmarshal([]byte(`{"prices":{"students":`+tc.students+`}}`), &dish))
			require.Equal(t, tc.want, dish.studentPriceCents())
		})
	}
}

func TestMenuImportClearsFixedPriceWhenDishChangesToWeight(t *testing.T) {
	db := utils.SetupTestContainer(t.Context(), t)
	canteen := model.Canteen{Name: "MENSA_GARCHING"}
	require.NoError(t, db.Create(&canteen).Error)

	store := func(pricing string) null.Int {
		t.Helper()
		var menu CanteenDays
		require.NoError(t, json.Unmarshal([]byte(`{"days":[{"date":"2026-12-15","dishes":[
			{"name":"Pasta","dish_type":"main","prices":{"students":`+pricing+`}}
		]}]}`), &menu))
		require.NoError(t, storeCanteenMenu(db, canteen.CanteenID, menu, 2026, 51))
		var servings []model.DishesOfTheWeek
		require.NoError(t, db.Find(&servings).Error)
		require.Len(t, servings, 1)
		return servings[0].PriceStudentCents
	}

	require.Equal(t, null.IntFrom(300), store(`{"base_price":3}`))
	require.False(t, store(`{"base_price":1,"price_per_unit":0.9,"unit":"100g"}`).Valid)
	require.Equal(t, null.IntFrom(500), store(`{"base_price":5,"price_per_unit":0,"unit":"100g"}`))
}

func TestMenuImportRepairsMissingWeeklyEntries(t *testing.T) {
	db, mock := dishImportTestDB(t)
	menu := CanteenDays{Days: []CanteenDate{{Date: "2026-11-04", Dates: []CanteenDish{{Name: "Pasta", DishType: "Pasta"}}}}}
	// An existing dish can still be missing its weekly mapping. The second run
	// must not add another mapping, even if other cafeterias were imported first.
	for run := 0; run < 2; run++ {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT .* FROM `dishes`").WithArgs("Pasta", int64(7), 1).
			WillReturnRows(sqlmock.NewRows([]string{"dish", "name", "type", "cafeteriaID"}).AddRow(42, "Pasta", "Pasta", 7))
		rows := sqlmock.NewRows([]string{"dishesOfTheWeek", "dishID", "year", "week", "day"})
		if run == 1 {
			rows.AddRow(1, 42, 2026, 45, 2)
		}
		mock.ExpectQuery("SELECT .* FROM `dishes_of_the_weeks`").WithArgs(2, int64(42), 45, 2026, 1).WillReturnRows(rows)
		if run == 0 {
			mock.ExpectExec("INSERT INTO `dishes_of_the_weeks`").WithArgs(2026, 45, 2, int64(42), nil, nil).WillReturnResult(sqlmock.NewResult(1, 1))
		}
		mock.ExpectCommit()
		require.NoError(t, storeCanteenMenu(db, 7, menu, 2026, 45))
	}
}

func TestInvalidMenuDoesNotWriteDishes(t *testing.T) {
	db, mock := dishImportTestDB(t)
	for _, date := range []string{"not-a-date", "2026-11-11"} {
		mock.ExpectBegin()
		mock.ExpectRollback()
		require.Error(t, storeCanteenMenu(db, 7, CanteenDays{Days: []CanteenDate{{Date: date}}}, 2026, 45))
	}
}

func TestMenuImportISOYearBoundaries(t *testing.T) {
	for _, tt := range []struct {
		date            string
		year, week, day int
	}{
		{"2025-12-28", 2025, 52, 6},
		{"2025-12-29", 2026, 1, 0},
		{"2026-12-28", 2026, 53, 0},
		{"2027-01-01", 2026, 53, 4},
		{"2027-01-04", 2027, 1, 0},
	} {
		t.Run(tt.date, func(t *testing.T) {
			db, mock := dishImportTestDB(t)
			menu := CanteenDays{Days: []CanteenDate{{Date: tt.date, Dates: []CanteenDish{{Name: "Pasta", DishType: "Pasta"}}}}}
			mock.ExpectBegin()
			mock.ExpectQuery("SELECT .* FROM `dishes`").WithArgs("Pasta", int64(7), 1).
				WillReturnRows(sqlmock.NewRows([]string{"dish", "name", "type", "cafeteriaID"}).AddRow(42, "Pasta", "Pasta", 7))
			mock.ExpectQuery("SELECT .* FROM `dishes_of_the_weeks`").
				WithArgs(tt.day, int64(42), tt.week, tt.year, 1).
				WillReturnRows(sqlmock.NewRows([]string{"dishesOfTheWeek", "dishID", "year", "week", "day"}))
			mock.ExpectExec("INSERT INTO `dishes_of_the_weeks`").
				WithArgs(tt.year, tt.week, tt.day, int64(42), nil, nil).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
			require.NoError(t, storeCanteenMenu(db, 7, menu, tt.year, tt.week))
		})
	}
}

func TestCanteenDirectoryNetworkFailure(t *testing.T) {
	old := webfetch.Client
	t.Cleanup(func() { webfetch.Client = old })
	webfetch.Client = &http.Client{Transport: dishImportTestTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	canteens, err := downloadCanteenNames(&CronService{})
	require.Nil(t, canteens)
	require.ErrorContains(t, err, "offline")
}

func TestCanteenDirectoryEmptyReturnsError(t *testing.T) {
	old := webfetch.Client
	t.Cleanup(func() { webfetch.Client = old })
	webfetch.Client = &http.Client{Transport: dishImportTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Body:       io.NopCloser(strings.NewReader(`[]`)),
		}, nil
	})}
	canteens, err := downloadCanteenNames(&CronService{})
	require.Nil(t, canteens)
	require.ErrorContains(t, err, "empty")
}

func TestDownloadCanteenNamesReturnsActiveCanteensAndSkipsRemoved(t *testing.T) {
	old := webfetch.Client
	t.Cleanup(func() { webfetch.Client = old })

	var requestedURLs []string
	webfetch.Client = &http.Client{Transport: dishImportTestTransport(func(r *http.Request) (*http.Response, error) {
		requestedURLs = append(requestedURLs, r.URL.String())
		if r.URL.Path == "/eat-api/enums/canteens.json" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body: io.NopCloser(strings.NewReader(`[
					{"enum_name":"MENSA_GARCHING","canteen_id":"mensa-garching","location":{"address":"Boltzmannstr. 19","latitude":48.26,"longitude":11.67}},
					{"enum_name":"MENSA_ARCISSTR","canteen_id":"mensa-arcisstr","location":{"address":"Arcisstr. 17","latitude":48.14,"longitude":11.56}},
					{"enum_name":"MENSA_GARCHING","canteen_id":"mensa-garching","location":{"address":"Boltzmannstr. 19","latitude":48.26,"longitude":11.67}}
				]`)),
			}, nil
		}
		if strings.HasSuffix(r.URL.Path, "/2026/45.json") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(`{"days":[{"date":"2026-11-04","dishes":[{"name":"Pasta","dish_type":"Pasta"}]}]}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Status:     "404 Not Found",
			Body:       io.NopCloser(strings.NewReader("not found")),
		}, nil
	})}

	db, mock := dishImportTestDB(t)
	// First entry: MENSA_GARCHING already exists (ID 7).
	mock.ExpectQuery("SELECT .* FROM `canteens`").WithArgs("MENSA_GARCHING", 1).
		WillReturnRows(sqlmock.NewRows([]string{"cafeteria", "name", "address", "latitude", "longitude"}).
			AddRow(7, "MENSA_GARCHING", "Old addr", 48.26, 11.67))
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `canteens`").
		WithArgs("MENSA_GARCHING", "Boltzmannstr. 19", 48.26, 11.67, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	// Second entry: MENSA_ARCISSTR is newly created (ID 8).
	mock.ExpectQuery("SELECT .* FROM `canteens`").WithArgs("MENSA_ARCISSTR", 1).
		WillReturnError(gorm.ErrRecordNotFound)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `canteens`").
		WithArgs("MENSA_ARCISSTR", "Arcisstr. 17", 48.14, 11.56).
		WillReturnResult(sqlmock.NewResult(8, 1))
	mock.ExpectCommit()

	// Third entry: duplicate MENSA_GARCHING is still upserted, but deduplicated in returned slice.
	mock.ExpectQuery("SELECT .* FROM `canteens`").WithArgs("MENSA_GARCHING", 1).
		WillReturnRows(sqlmock.NewRows([]string{"cafeteria", "name", "address", "latitude", "longitude"}).
			AddRow(7, "MENSA_GARCHING", "Boltzmannstr. 19", 48.26, 11.67))
	mock.ExpectBegin()
	mock.ExpectExec("UPDATE `canteens`").
		WithArgs("MENSA_GARCHING", "Boltzmannstr. 19", 48.26, 11.67, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	active, err := downloadCanteenNames(&CronService{db: db})
	require.NoError(t, err)
	require.Len(t, active, 2)
	require.Equal(t, int64(7), active[0].CanteenID)
	require.Equal(t, "MENSA_GARCHING", active[0].Name)
	require.Equal(t, int64(8), active[1].CanteenID)
	require.Equal(t, "MENSA_ARCISSTR", active[1].Name)

	// Passing active to downloadDailyDishesAt must NOT re-query `canteens`
	// and must only fetch menus for the active canteens.
	for _, canteenID := range []int64{7, 8} {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT .* FROM `dishes`").WithArgs("Pasta", canteenID, 1).
			WillReturnRows(sqlmock.NewRows([]string{"dish", "name", "type", "cafeteriaID"}).AddRow(42, "Pasta", "Pasta", canteenID))
		mock.ExpectQuery("SELECT .* FROM `dishes_of_the_weeks`").WithArgs(2, int64(42), 45, 2026, 1).
			WillReturnRows(sqlmock.NewRows([]string{"dishesOfTheWeek", "dishID", "year", "week", "day"}).AddRow(1, 42, 2026, 45, 2))
		mock.ExpectCommit()
	}

	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
	require.NoError(t, downloadDailyDishesAt(&CronService{db: db}, now, active))
	require.Equal(t, []string{
		"https://tum-dev.github.io/eat-api/enums/canteens.json",
		"https://tum-dev.github.io/eat-api/mensa-garching/2026/45.json",
		"https://tum-dev.github.io/eat-api/mensa-garching/2026/46.json",
		"https://tum-dev.github.io/eat-api/mensa-arcisstr/2026/45.json",
		"https://tum-dev.github.io/eat-api/mensa-arcisstr/2026/46.json",
	}, requestedURLs)
}

func TestDownloadDailyDishesFetchesCurrentAndNextWeek(t *testing.T) {
	old := webfetch.Client
	t.Cleanup(func() { webfetch.Client = old })

	var requestedURLs []string
	webfetch.Client = &http.Client{Transport: dishImportTestTransport(func(r *http.Request) (*http.Response, error) {
		requestedURLs = append(requestedURLs, r.URL.String())
		if strings.HasSuffix(r.URL.Path, "/2026/45.json") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(`{"days":[{"date":"2026-11-04","dishes":[{"name":"Pasta","dish_type":"Pasta"}]}]}`)),
			}, nil
		}
		// Next week (46) not published yet -> 404 must be tolerated gracefully.
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Status:     "404 Not Found",
			Body:       io.NopCloser(strings.NewReader("not found")),
		}, nil
	})}

	db, mock := dishImportTestDB(t)
	mock.ExpectQuery("SELECT \\* FROM `canteens`").WillReturnRows(
		sqlmock.NewRows([]string{"cafeteria", "name"}).AddRow(7, "MENSA_GARCHING"),
	)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM `dishes`").WithArgs("Pasta", int64(7), 1).
		WillReturnRows(sqlmock.NewRows([]string{"dish", "name", "type", "cafeteriaID"}).AddRow(42, "Pasta", "Pasta", 7))
	mock.ExpectQuery("SELECT .* FROM `dishes_of_the_weeks`").WithArgs(2, int64(42), 45, 2026, 1).
		WillReturnRows(sqlmock.NewRows([]string{"dishesOfTheWeek", "dishID", "year", "week", "day"}).AddRow(1, 42, 2026, 45, 2))
	mock.ExpectCommit()

	now := time.Date(2026, time.November, 4, 12, 0, 0, 0, time.UTC)
	require.NoError(t, downloadDailyDishesAt(&CronService{db: db}, now, nil))
	require.Equal(t, []string{
		"https://tum-dev.github.io/eat-api/mensa-garching/2026/45.json",
		"https://tum-dev.github.io/eat-api/mensa-garching/2026/46.json",
	}, requestedURLs)
}

func TestAddDishTagsToMappingDeduplicatesAndExcludes(t *testing.T) {
	db, mock := dishImportTestDB(t)
	// Tag 10 matched twice via two expressions; tag 20 matched and excluded.
	mock.ExpectQuery("SELECT `nameTagID` FROM `included_dish_name_tag_options`").
		WithArgs("currywurst mit chicken hähnchen").
		WillReturnRows(sqlmock.NewRows([]string{"nameTagID"}).AddRow(10).AddRow(10).AddRow(20))
	mock.ExpectQuery("SELECT `nameTagID` FROM `excluded_dish_name_tag_options`").
		WithArgs("currywurst mit chicken hähnchen").
		WillReturnRows(sqlmock.NewRows([]string{"nameTagID"}).AddRow(20))
	// Only tag 10 should be inserted once via FirstOrCreate.
	mock.ExpectQuery("SELECT .* FROM `dish_to_dish_name_tags`").
		WithArgs(int64(99), int64(10), 1).
		WillReturnRows(sqlmock.NewRows([]string{"dishToDishNameTag", "dishID", "nameTagID"}))
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO `dish_to_dish_name_tags`").
		WithArgs(int64(99), int64(10)).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	addDishTagsToMapping(99, "Currywurst mit Chicken Hähnchen", db)
}

func TestDownloadDailyDishesCrossesISOYearBoundary(t *testing.T) {
	old := webfetch.Client
	t.Cleanup(func() { webfetch.Client = old })

	var requestedURLs []string
	webfetch.Client = &http.Client{Transport: dishImportTestTransport(func(r *http.Request) (*http.Response, error) {
		requestedURLs = append(requestedURLs, r.URL.String())
		if strings.HasSuffix(r.URL.Path, "/2026/53.json") {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(`{"days":[{"date":"2026-12-28","dishes":[{"name":"Pasta","dish_type":"Pasta"}]}]}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Status:     "404 Not Found",
			Body:       io.NopCloser(strings.NewReader("not found")),
		}, nil
	})}

	db, mock := dishImportTestDB(t)
	mock.ExpectQuery("SELECT \\* FROM `canteens`").WillReturnRows(
		sqlmock.NewRows([]string{"cafeteria", "name"}).AddRow(7, "MENSA_GARCHING"),
	)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM `dishes`").WithArgs("Pasta", int64(7), 1).
		WillReturnRows(sqlmock.NewRows([]string{"dish", "name", "type", "cafeteriaID"}).AddRow(42, "Pasta", "Pasta", 7))
	mock.ExpectQuery("SELECT .* FROM `dishes_of_the_weeks`").WithArgs(0, int64(42), 53, 2026, 1).
		WillReturnRows(sqlmock.NewRows([]string{"dishesOfTheWeek", "dishID", "year", "week", "day"}).AddRow(1, 42, 2026, 53, 0))
	mock.ExpectCommit()

	// 2026-12-28 is Monday of ISO week 2026-W53; +7 days is ISO week 2027-W01.
	now := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	require.NoError(t, downloadDailyDishesAt(&CronService{db: db}, now, nil))
	require.Equal(t, []string{
		"https://tum-dev.github.io/eat-api/mensa-garching/2026/53.json",
		"https://tum-dev.github.io/eat-api/mensa-garching/2027/01.json",
	}, requestedURLs)
}

func TestBackfillMissingDishNameTags(t *testing.T) {
	db, mock := dishImportTestDB(t)
	mock.ExpectQuery("SELECT dish, name FROM `dishes`").WillReturnRows(
		sqlmock.NewRows([]string{"dish", "name"}).AddRow(5, "Kürbis Suppe"),
	)
	mock.ExpectQuery("SELECT `nameTagID` FROM `included_dish_name_tag_options`").
		WithArgs("kürbis suppe").
		WillReturnRows(sqlmock.NewRows([]string{"nameTagID"}).AddRow(3))
	mock.ExpectQuery("SELECT `nameTagID` FROM `excluded_dish_name_tag_options`").
		WithArgs("kürbis suppe").
		WillReturnRows(sqlmock.NewRows([]string{"nameTagID"}))
	mock.ExpectQuery("SELECT .* FROM `dish_to_dish_name_tags`").
		WithArgs(int64(5), int64(3), 1).
		WillReturnRows(sqlmock.NewRows([]string{"dishToDishNameTag", "dishID", "nameTagID"}).AddRow(1, 5, 3))

	require.NoError(t, BackfillMissingDishNameTags(db))
}
