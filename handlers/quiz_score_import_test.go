package handlers

import (
	"encoding/json"
	"errors"
	"testing"

	"itii-assist/models"

	"github.com/glebarez/sqlite"
	"github.com/gofiber/fiber/v3"
	"gorm.io/gorm"
)

func TestInsertQuizScoresValidatesWholeBatchAndPreservesExistingGrades(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&models.AssignmentSubItem{}, &models.AssignmentAttendanceLink{}, &models.Score{}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"CREATE TABLE course_sections (id INTEGER, course_id TEXT, section_no INTEGER)",
		"CREATE TABLE course_section_students (course_section_id INTEGER, student_id INTEGER)",
		"CREATE TABLE students (id INTEGER, student_id TEXT, full_name TEXT, email TEXT)",
		"INSERT INTO course_sections VALUES (1, 'c', 1)",
		"INSERT INTO course_section_students VALUES (1, 1), (1, 2)",
		"INSERT INTO students VALUES (1, '001', 'First', ''), (2, '002', 'Second', '')",
	} {
		if err := db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	assignment := models.Assignment{ID: 7, CourseID: "c", AssignmentType: "quiz", MaxScore: 10}
	importScores := func(payload string, wantStatus int) {
		t.Helper()
		var input quizScoreImport
		if err := json.Unmarshal([]byte(payload), &input); err != nil {
			t.Fatal(err)
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			return insertQuizScores(tx, assignment, input, 9)
		})
		var inputError *fiber.Error
		if wantStatus == 200 && err == nil {
			return
		}
		if wantStatus == 200 || !errors.As(err, &inputError) || inputError.Code != wantStatus {
			t.Fatalf("import %s: expected status %d, got %v", payload, wantStatus, err)
		}
	}

	importScores(`{"scores":[{"student_id":1,"score":0}]}`, 200)
	importScores(`{"scores":[{"student_id":2,"score":8.5},{"student_id":1,"score":3}]}`, 409)
	importScores(`{"scores":[{"student_id":2,"score":8.5},{"student_id":3,"score":8}]}`, 400)
	importScores(`{"scores":[{"student_id":2,"score":8.5},{"student_id":2,"score":3}]}`, 400)
	importScores(`{"scores":[{"student_id":2,"score":10.01}]}`, 400)
	importScores(`{"scores":[{"student_id":2}]}`, 400)
	var scores []models.Score
	if err := db.Select("student_id", "score", "status").Find(&scores).Error; err != nil {
		t.Fatal(err)
	}
	if len(scores) != 1 || *scores[0].StudentID != 1 || scores[0].Score != 0 || scores[0].Status != "graded" {
		t.Fatalf("rejected batches changed scores: %+v", scores)
	}

	item := models.AssignmentSubItem{AssignmentID: assignment.ID, Name: "Item 1", MaxScore: 5}
	if err := db.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	importScores(`{"scores":[{"student_id":2,"score":3}]}`, 400)
	importScores(`{"sub_item_id":1,"scores":[{"student_id":2,"score":5.01}]}`, 400)
	importScores(`{"sub_item_id":1,"scores":[{"student_id":2,"score":4.75}]}`, 200)
	importScores(`{"sub_item_id":1,"scores":[{"student_id":2,"score":4.75}]}`, 409)
}
