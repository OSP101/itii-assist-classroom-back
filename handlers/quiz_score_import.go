package handlers

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"itii-assist/config"
	"itii-assist/models"
	"itii-assist/repositories"
	"itii-assist/utils"

	"github.com/gofiber/fiber/v3"
	"gorm.io/gorm"
)

const maxQuizImportRows = 2000

type quizScoreImport struct {
	AssignmentID uint  `json:"assignment_id"`
	SubItemID    *uint `json:"sub_item_id"`
	Scores       []struct {
		StudentID uint     `json:"student_id"`
		Score     *float64 `json:"score"`
	} `json:"scores"`
}

func ImportQuizScoresHandler(c fiber.Ctx) error {
	var input quizScoreImport
	if err := c.Bind().JSON(&input); err != nil || input.AssignmentID == 0 ||
		len(input.Scores) == 0 || len(input.Scores) > maxQuizImportRows {
		return c.Status(400).JSON(fiber.Map{"success": false, "message": "Provide 1–2000 Quiz scores."})
	}

	userID := c.Locals("user_id").(uint)
	var assignment models.Assignment
	err := config.DB.Transaction(func(tx *gorm.DB) error {
		if err := repositories.LockQuizzesForScoring(tx, []uint{input.AssignmentID}); err != nil {
			return err
		}
		err := tx.Where("assignment_type = ?", "quiz").First(&assignment, input.AssignmentID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fiber.NewError(404, "Quiz not found.")
		}
		if err != nil {
			return err
		}
		return insertQuizScores(tx, assignment, input, userID)
	})
	if err != nil {
		var inputError *fiber.Error
		if errors.As(err, &inputError) {
			return c.Status(inputError.Code).JSON(fiber.Map{"success": false, "message": inputError.Message})
		}
		return c.Status(500).JSON(fiber.Map{"success": false, "message": "Failed to import Quiz scores."})
	}

	repositories.InvalidateCourseOverviewCacheByAssignment(assignment.ID)
	entries := make([]fiber.Map, 0, len(input.Scores))
	for _, row := range input.Scores {
		entry := fiber.Map{"student_id": row.StudentID, "score": *row.Score}
		if input.SubItemID != nil {
			entry["sub_item_id"] = *input.SubItemID
		}
		entries = append(entries, entry)
	}
	logCourseActivity(c, assignment.CourseID, userID, "bulk_submit_scores", "score", "assignment", assignment.ID, assignment.Name,
		withItemEntries(fiber.Map{"count": len(entries)}, "graded_scores", entries))
	return c.JSON(fiber.Map{"success": true, "data": fiber.Map{"count": len(entries)}})
}

func insertQuizScores(tx *gorm.DB, assignment models.Assignment, input quizScoreImport, graderID uint) error {
	subItems, err := loadScoreSubItems(tx, []uint{assignment.ID})
	if err != nil {
		return err
	}
	maxScore := assignment.MaxScore
	if input.SubItemID != nil {
		found := false
		for _, item := range subItems {
			if item.ID == *input.SubItemID {
				maxScore = item.MaxScore
				found = true
				break
			}
		}
		if !found {
			return fiber.NewError(400, "The selected Quiz item no longer exists.")
		}
	} else if len(subItems) > 0 {
		return fiber.NewError(400, "Select a Quiz item to import scores.")
	}

	students, err := loadScoreStudents(tx, assignment.CourseID, "", "")
	if err != nil {
		return err
	}
	roster := make(map[uint]string, len(students))
	for _, student := range students {
		roster[student.ID] = student.StudentID
	}

	now := time.Now()
	studentIDs := make([]uint, 0, len(input.Scores))
	scores := make([]models.Score, 0, len(input.Scores))
	seen := make(map[uint]bool, len(input.Scores))
	for _, row := range input.Scores {
		code, enrolled := roster[row.StudentID]
		if !enrolled {
			return fiber.NewError(400, "A student is no longer enrolled in this course.")
		}
		if seen[row.StudentID] {
			return fiber.NewError(400, fmt.Sprintf("Duplicate student ID %s.", code))
		}
		if row.Score == nil {
			return fiber.NewError(400, fmt.Sprintf("Missing score for %s.", code))
		}
		if err := utils.ValidateScoreValue(*row.Score, maxScore); err != nil {
			return fiber.NewError(400, fmt.Sprintf("%s: %s", code, err))
		}
		seen[row.StudentID] = true
		studentIDs = append(studentIDs, row.StudentID)
		scores = append(scores, models.Score{
			AssignmentID: assignment.ID, StudentID: &row.StudentID, SubItemID: input.SubItemID,
			Score: *row.Score, GradedBy: &graderID, GradedAt: &now, Status: "graded",
		})
	}

	if err := validateQuizImportAttendance(tx, assignment, studentIDs, roster); err != nil {
		return err
	}
	existing := tx.Model(&models.Score{}).Where("assignment_id = ? AND student_id IN ?", assignment.ID, studentIDs)
	if input.SubItemID == nil {
		existing = existing.Where("sub_item_id IS NULL")
	} else {
		existing = existing.Where("sub_item_id = ?", *input.SubItemID)
	}
	var existingStudentIDs []uint
	if err := existing.Limit(1).Pluck("student_id", &existingStudentIDs).Error; err != nil {
		return err
	}
	if len(existingStudentIDs) > 0 {
		return fiber.NewError(409, fmt.Sprintf("Student %s already has a score. Refresh the preview and try again.", roster[existingStudentIDs[0]]))
	}
	return tx.CreateInBatches(&scores, 200).Error
}

func validateQuizImportAttendance(tx *gorm.DB, assignment models.Assignment, studentIDs []uint, roster map[uint]string) error {
	sessions, err := loadAssignmentLinkedSessions(tx, scoreAssignmentRow{
		ID: assignment.ID, LinkedAttendanceSessionID: assignment.LinkedAttendanceSessionID,
	})
	if err != nil || len(sessions) == 0 {
		return err
	}
	sessionIDs := make([]uint, 0, len(sessions))
	for _, session := range sessions {
		sessionIDs = append(sessionIDs, session.ID)
	}
	statuses, err := loadAttendanceStatusMap(tx, sessionIDs, studentIDs)
	if err != nil {
		return err
	}
	required := 1
	if strings.TrimSpace(assignment.AttendanceCondition) == "and" {
		required = len(sessions)
	}
	for _, studentID := range studentIDs {
		attended := 0
		for _, sessionID := range sessionIDs {
			status := statuses[studentID][sessionID]
			if status != "" && status != "absent" {
				attended++
			}
		}
		if attended < required {
			return fiber.NewError(400, fmt.Sprintf("Student %s does not meet the linked attendance requirement.", roster[studentID]))
		}
	}
	return nil
}
