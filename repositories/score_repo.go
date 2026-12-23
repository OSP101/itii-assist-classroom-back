package repositories

import (
	"itii-assist/config"
	"itii-assist/models"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ============================================================
// Score
// ============================================================

type ScoreRecord struct {
	Student  StudentBasic `json:"student"`
	Score    *float64     `json:"score"`
	Comment  string       `json:"comment"`
	GradedBy *uint        `json:"graded_by"`
	GradedAt *time.Time   `json:"graded_at"`
	Status   string       `json:"status"`
}

type StudentBasic struct {
	ID        uint   `json:"id"`
	StudentID string `json:"student_id"`
	FullName  string `json:"full_name"`
	Email     string `json:"email"`
}

func GetScoresForAssignment(assignmentID uint) ([]models.Score, error) {
	var scores []models.Score
	err := config.DB.Where("assignment_id = ?", assignmentID).Find(&scores).Error
	return scores, err
}

func SubmitScore(score *models.Score) error {
	_, err := SubmitScoreReturningPrevious(score)
	return err
}

// SubmitScoreReturningPrevious upserts a score and hands back the row as it was
// before the write, or nil when this is the first grade for the pair. The
// previous value is only knowable inside this function's own lookup: a caller
// that queried for it separately would race with a concurrent grader and could
// report a "from" value that was never the one being replaced.
func SubmitScoreReturningPrevious(score *models.Score) (*models.Score, error) {
	var previous *models.Score
	err := config.DB.Transaction(func(tx *gorm.DB) error {
		if err := LockQuizzesForScoring(tx, []uint{score.AssignmentID}); err != nil {
			return err
		}
		var err error
		previous, err = upsertScoreReturningPrevious(tx, score)
		return err
	})
	if err != nil {
		return nil, err
	}
	InvalidateCourseOverviewCacheByAssignment(score.AssignmentID)
	return previous, nil
}

// LockQuizzesForScoring serializes score writes with imports. Main scores do
// not have the database uniqueness constraint that protects sub-item scores.
func LockQuizzesForScoring(tx *gorm.DB, assignmentIDs []uint) error {
	if len(assignmentIDs) == 0 {
		return nil
	}
	var quizzes []models.Assignment
	return tx.Select("id").Where("assignment_type = ? AND id IN ?", "quiz", assignmentIDs).
		Order("id").Clauses(clause.Locking{Strength: "UPDATE"}).Find(&quizzes).Error
}

func upsertScoreReturningPrevious(db *gorm.DB, score *models.Score) (*models.Score, error) {
	now := time.Now()
	score.GradedAt = &now
	score.Status = "graded"

	// Upsert: try to find existing record
	var existing models.Score
	q := db.Where("assignment_id = ? AND student_id = ?", score.AssignmentID, score.StudentID)
	if score.SubItemID != nil {
		q = q.Where("sub_item_id = ?", score.SubItemID)
	} else {
		q = q.Where("sub_item_id IS NULL")
	}

	result := q.Limit(1).Find(&existing)
	if result.Error != nil {
		return nil, result.Error
	}
	if result.RowsAffected > 0 {
		previous := existing

		// Update
		existing.Score = score.Score
		existing.Comment = score.Comment
		existing.GradedBy = score.GradedBy
		existing.GradedAt = &now
		existing.Status = "graded"
		if err := db.Save(&existing).Error; err != nil {
			return nil, err
		}
		return &previous, nil
	}

	if err := db.Create(score).Error; err != nil {
		return nil, err
	}
	return nil, nil
}

func BulkUpsertScores(scores []models.Score) error {
	seenAssignments := make(map[uint]struct{})
	assignmentIDs := make([]uint, 0, 1)
	for _, score := range scores {
		if _, seen := seenAssignments[score.AssignmentID]; seen {
			continue
		}
		seenAssignments[score.AssignmentID] = struct{}{}
		assignmentIDs = append(assignmentIDs, score.AssignmentID)
	}
	err := config.DB.Transaction(func(tx *gorm.DB) error {
		if err := LockQuizzesForScoring(tx, assignmentIDs); err != nil {
			return err
		}

		now := time.Now()
		for i := range scores {
			scores[i].GradedAt = &now
			scores[i].Status = "graded"

			var existing models.Score
			q := tx.Where("assignment_id = ? AND student_id = ?", scores[i].AssignmentID, scores[i].StudentID)
			if scores[i].SubItemID != nil {
				q = q.Where("sub_item_id = ?", scores[i].SubItemID)
			} else {
				q = q.Where("sub_item_id IS NULL")
			}

			result := q.Limit(1).Find(&existing)
			if result.Error != nil {
				return result.Error
			}

			if result.RowsAffected > 0 {
				existing.Score = scores[i].Score
				existing.Comment = scores[i].Comment
				existing.GradedBy = scores[i].GradedBy
				existing.GradedAt = &now
				existing.Status = "graded"
				if err := tx.Save(&existing).Error; err != nil {
					return err
				}
				continue
			}

			if err := tx.Create(&scores[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})

	if err != nil {
		return err
	}

	// Invalidated after the transaction commits, not inside it: dropping the
	// cache mid-transaction would let a concurrent read repopulate it from
	// pre-commit data, leaving a stale entry behind that nothing would clear.
	//
	// Every distinct assignment is invalidated rather than assuming the batch
	// shares one course — nothing in the signature guarantees that, and the
	// cost is one deduplicated lookup per assignment.
	for _, assignmentID := range assignmentIDs {
		InvalidateCourseOverviewCacheByAssignment(assignmentID)
	}
	return nil
}

// GetScoreMatrix returns a map of studentID -> assignmentID -> score
type ScoreMatrixRow struct {
	StudentID    uint    `json:"student_id"`
	AssignmentID uint    `json:"assignment_id"`
	Score        float64 `json:"score"`
}

func GetScoreMatrix(courseID string) ([]ScoreMatrixRow, error) {
	var rows []ScoreMatrixRow
	err := config.DB.Raw(`
		SELECT sc.student_id, sc.assignment_id, sc.score
		FROM scores sc
		JOIN assignments a ON a.id = sc.assignment_id
		WHERE a.course_id = ? AND sc.sub_item_id IS NULL AND sc.student_id IS NOT NULL
	`, courseID).Scan(&rows).Error
	return rows, err
}

// ============================================================
// Score Edit Request
// ============================================================

func CreateScoreEditRequest(req *models.ScoreEditRequest) error {
	req.Status = "pending"
	req.CreatedAt = time.Now()
	return config.DB.Create(req).Error
}

func GetPendingEditRequests(courseID string) ([]models.ScoreEditRequest, error) {
	var requests []models.ScoreEditRequest
	err := config.DB.Raw(`
		SELECT ser.* FROM score_edit_requests ser
		JOIN scores s ON s.id = ser.score_id
		JOIN assignments a ON a.id = s.assignment_id
		WHERE a.course_id = ? AND ser.status = 'pending'
		ORDER BY ser.created_at DESC
	`, courseID).Scan(&requests).Error
	return requests, err
}

func ReviewEditRequest(id uint, approved bool, reviewerID uint, comment string) error {
	db := config.DB
	var req models.ScoreEditRequest
	if err := db.First(&req, id).Error; err != nil {
		return err
	}

	now := time.Now()
	req.Status = "rejected"
	if approved {
		req.Status = "approved"
		// Apply score update
		db.Model(&models.Score{}).Where("id = ?", req.ScoreID).Updates(map[string]interface{}{
			"score":     req.NewScore,
			"graded_at": now,
		})
	}
	req.ReviewedBy = &reviewerID
	req.ReviewedAt = &now
	req.ReviewComment = comment
	if err := db.Save(&req).Error; err != nil {
		return err
	}

	// An approved request rewrites a score, so the overview it feeds is stale.
	// Resolved through the score rather than the request, which has no
	// assignment reference of its own.
	if approved {
		var assignmentID uint
		if err := db.Model(&models.Score{}).
			Select("assignment_id").
			Where("id = ?", req.ScoreID).
			Scan(&assignmentID).Error; err == nil {
			InvalidateCourseOverviewCacheByAssignment(assignmentID)
		}
	}
	return nil
}
