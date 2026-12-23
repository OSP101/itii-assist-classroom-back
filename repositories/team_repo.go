package repositories

import (
	"crypto/rand"
	"fmt"
	"itii-assist/config"
	"itii-assist/models"
	"math/big"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ============================================================
// StudentGroup (Teams)
// ============================================================

type TeamMember struct {
	ID        uint   `json:"id"`
	StudentID string `json:"student_id"`
	FullName  string `json:"full_name"`
	Email     string `json:"email"`
	JoinedAt  string `json:"joined_at"`
}

type TeamWithMembers struct {
	ID          uint         `json:"id"`
	Name        string       `json:"name"`
	CourseID    string       `json:"course_id"`
	GroupType   string       `json:"group_type"`
	WeekNumber  *int         `json:"week_number"`
	Members     []TeamMember `json:"members"`
	MemberCount int          `json:"member_count"`
	CreatedAt   time.Time    `json:"created_at"`
}

type TeamCreateInput struct {
	Name      string `json:"name"`
	MemberIDs []uint `json:"member_ids"`
}

func normalizeTeamGroupType(groupType string) string {
	switch strings.ToLower(strings.TrimSpace(groupType)) {
	case "temporary", "weekly":
		return "temporary"
	default:
		return "permanent"
	}
}

// getEnrolledStudentIDs คืนชุด student_id ทั้งหมดที่ลงทะเบียนใน section ของรายวิชานี้
func getEnrolledStudentIDs(courseID string) (map[uint]struct{}, error) {
	var rows []struct {
		StudentID uint `gorm:"column:student_id"`
	}
	if err := config.DB.Raw(`
		SELECT DISTINCT css.student_id
		FROM course_section_students css
		JOIN course_sections cs ON cs.id = css.course_section_id
		WHERE cs.course_id = ?
	`, courseID).Scan(&rows).Error; err != nil {
		return nil, err
	}

	ids := make(map[uint]struct{}, len(rows))
	for _, row := range rows {
		ids[row.StudentID] = struct{}{}
	}
	return ids, nil
}

// getExistingGroupMemberships คืน map[student_id]ชื่อกลุ่ม สำหรับสมาชิกที่ถูกจัดกลุ่มไปแล้ว
// ในรายวิชา/ประเภทกลุ่ม/สัปดาห์ (กรณีกลุ่มรายสัปดาห์) ที่ระบุ
func getExistingGroupMemberships(courseID string, normalizedGroupType string, weekNumber *int) (map[uint]string, error) {
	query := config.DB.Table("student_group_members sgm").
		Select("sgm.student_id, sg.name as group_name, sg.week_number").
		Joins("JOIN student_groups sg ON sg.id = sgm.group_id").
		Where("sg.course_id = ? AND sg.group_type = ?", courseID, normalizedGroupType)
	if normalizedGroupType == "temporary" && weekNumber != nil {
		query = query.Where("sg.week_number = ?", *weekNumber)
	}

	var rows []struct {
		StudentID  uint   `gorm:"column:student_id"`
		GroupName  string `gorm:"column:group_name"`
		WeekNumber *int   `gorm:"column:week_number"`
	}
	if err := query.Scan(&rows).Error; err != nil {
		return nil, err
	}

	memberships := make(map[uint]string, len(rows))
	for _, row := range rows {
		memberships[row.StudentID] = row.GroupName
	}
	return memberships, nil
}

func ValidateTeamInputs(courseID string, groupType string, weekNumber *int, teams []TeamCreateInput) []string {
	normalizedGroupType := normalizeTeamGroupType(groupType)
	errors := make([]string, 0)

	if len(teams) == 0 {
		return []string{"กรุณาระบุข้อมูลกลุ่ม"}
	}

	if normalizedGroupType == "temporary" && weekNumber == nil {
		return []string{"กรุณาระบุสัปดาห์สำหรับกลุ่มรายสัปดาห์"}
	}

	enrolledStudentIDs, err := getEnrolledStudentIDs(courseID)
	if err != nil {
		return []string{"ไม่สามารถตรวจสอบรายชื่อนักศึกษาในรายวิชาได้"}
	}

	existingMemberships, err := getExistingGroupMemberships(courseID, normalizedGroupType, weekNumber)
	if err != nil {
		return []string{"ไม่สามารถตรวจสอบสมาชิกกลุ่มเดิมได้"}
	}

	seenTeamNames := make(map[string]string, len(teams))
	seenMembers := make(map[uint]string)

	for idx, team := range teams {
		teamName := strings.TrimSpace(team.Name)
		if teamName == "" {
			errors = append(errors, fmt.Sprintf("กลุ่มลำดับที่ %d ยังไม่ได้ระบุชื่อกลุ่ม", idx+1))
			continue
		}

		normalizedName := strings.ToLower(teamName)
		if existingName, ok := seenTeamNames[normalizedName]; ok && existingName != teamName {
			errors = append(errors, fmt.Sprintf("ชื่อกลุ่ม \"%s\" ซ้ำกับ \"%s\" ในข้อมูลที่นำเข้า", teamName, existingName))
		} else if ok {
			errors = append(errors, fmt.Sprintf("ชื่อกลุ่ม \"%s\" ซ้ำในข้อมูลที่นำเข้า", teamName))
		} else {
			seenTeamNames[normalizedName] = teamName
		}

		if len(team.MemberIDs) == 0 {
			errors = append(errors, fmt.Sprintf("กลุ่ม \"%s\" ยังไม่มีสมาชิก", teamName))
			continue
		}

		teamSeenMembers := make(map[uint]struct{}, len(team.MemberIDs))
		for _, memberID := range team.MemberIDs {
			if _, ok := enrolledStudentIDs[memberID]; !ok {
				errors = append(errors, fmt.Sprintf("กลุ่ม \"%s\" มีนักศึกษาที่ไม่ได้อยู่ในรายวิชานี้ (ID: %d)", teamName, memberID))
				continue
			}

			if _, ok := teamSeenMembers[memberID]; ok {
				errors = append(errors, fmt.Sprintf("กลุ่ม \"%s\" มีสมาชิกซ้ำในกลุ่มเดียวกัน (ID: %d)", teamName, memberID))
				continue
			}
			teamSeenMembers[memberID] = struct{}{}

			if existingGroupName, ok := existingMemberships[memberID]; ok {
				errors = append(errors, fmt.Sprintf("กลุ่ม \"%s\" มีสมาชิกที่อยู่ในกลุ่ม \"%s\" อยู่แล้ว", teamName, existingGroupName))
				continue
			}

			if importedGroupName, ok := seenMembers[memberID]; ok {
				errors = append(errors, fmt.Sprintf("นักศึกษา ID %d ถูกระบุซ้ำในกลุ่ม \"%s\" และ \"%s\"", memberID, importedGroupName, teamName))
				continue
			}
			seenMembers[memberID] = teamName
		}
	}

	return errors
}

func GetTeamsByCourse(courseID string, groupType string, weekNumber *int) ([]TeamWithMembers, error) {
	db := config.DB

	query := db.Model(&models.StudentGroup{}).Where("course_id = ?", courseID)
	if groupType == "permanent" {
		query = query.Where("group_type = 'permanent'")
	} else if groupType == "temporary" || groupType == "weekly" {
		query = query.Where("group_type = 'temporary'")
		if weekNumber != nil {
			query = query.Where("week_number = ?", *weekNumber)
		}
	}

	var groups []models.StudentGroup
	if err := query.Order("id ASC").Find(&groups).Error; err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return []TeamWithMembers{}, nil
	}

	// Collect group IDs
	groupIDs := make([]uint, len(groups))
	for i, g := range groups {
		groupIDs[i] = g.ID
	}

	// Fetch members with student info
	type memberRow struct {
		GroupID   uint   `gorm:"column:group_id"`
		JoinedAt  string `gorm:"column:joined_at"`
		StudentID uint   `gorm:"column:student_id"`
		StuID     string `gorm:"column:stu_id"`
		FullName  string `gorm:"column:full_name"`
		Email     string `gorm:"column:email"`
	}
	var rows []memberRow
	db.Raw(`
		SELECT sgm.group_id, sgm.joined_at, sgm.student_id,
		       s.student_id as stu_id, s.full_name, s.email
		FROM student_group_members sgm
		JOIN students s ON s.id = sgm.student_id
		WHERE sgm.group_id IN ?
		ORDER BY sgm.student_id ASC
	`, groupIDs).Scan(&rows)

	// Index members by group_id
	memberMap := map[uint][]TeamMember{}
	for _, r := range rows {
		memberMap[r.GroupID] = append(memberMap[r.GroupID], TeamMember{
			ID:        r.StudentID,
			StudentID: r.StuID,
			FullName:  r.FullName,
			Email:     r.Email,
			JoinedAt:  r.JoinedAt,
		})
	}

	result := make([]TeamWithMembers, len(groups))
	for i, g := range groups {
		members := memberMap[g.ID]
		if members == nil {
			members = []TeamMember{}
		}
		result[i] = TeamWithMembers{
			ID:          g.ID,
			Name:        g.Name,
			CourseID:    g.CourseID,
			GroupType:   g.GroupType,
			WeekNumber:  g.WeekNumber,
			Members:     members,
			MemberCount: len(members),
			CreatedAt:   g.CreatedAt,
		}
	}
	return result, nil
}

func GetTeamByID(teamID uint, courseID string) (*TeamWithMembers, error) {
	db := config.DB
	var g models.StudentGroup
	if err := db.Where("id = ? AND course_id = ?", teamID, courseID).First(&g).Error; err != nil {
		return nil, err
	}

	type memberRow struct {
		JoinedAt  string `gorm:"column:joined_at"`
		StudentID uint   `gorm:"column:student_id"`
		StuID     string `gorm:"column:stu_id"`
		FullName  string `gorm:"column:full_name"`
		Email     string `gorm:"column:email"`
	}
	var rows []memberRow
	db.Raw(`
		SELECT sgm.joined_at, sgm.student_id,
		       s.student_id as stu_id, s.full_name, s.email
		FROM student_group_members sgm
		JOIN students s ON s.id = sgm.student_id
		WHERE sgm.group_id = ?
		ORDER BY sgm.student_id ASC
	`, g.ID).Scan(&rows)

	members := make([]TeamMember, len(rows))
	for i, r := range rows {
		members[i] = TeamMember{
			ID:        r.StudentID,
			StudentID: r.StuID,
			FullName:  r.FullName,
			Email:     r.Email,
			JoinedAt:  r.JoinedAt,
		}
	}

	return &TeamWithMembers{
		ID:          g.ID,
		Name:        g.Name,
		CourseID:    g.CourseID,
		GroupType:   g.GroupType,
		WeekNumber:  g.WeekNumber,
		Members:     members,
		MemberCount: len(members),
		CreatedAt:   g.CreatedAt,
	}, nil
}

func CreateTeam(courseID string, name string, groupType string, weekNumber *int, memberIDs []uint) (*TeamWithMembers, error) {
	db := config.DB
	now := time.Now()
	normalizedGroupType := normalizeTeamGroupType(groupType)

	group := models.StudentGroup{
		CourseID:  courseID,
		Name:      name,
		GroupType: normalizedGroupType,
		CreatedAt: now,
	}
	if normalizedGroupType == "temporary" {
		group.WeekNumber = weekNumber
	}

	if err := db.Create(&group).Error; err != nil {
		return nil, err
	}

	if len(memberIDs) > 0 {
		members := make([]models.StudentGroupMember, len(memberIDs))
		for i, sid := range memberIDs {
			members[i] = models.StudentGroupMember{
				GroupID:   group.ID,
				StudentID: sid,
				JoinedAt:  now,
			}
		}
		db.Create(&members)
	}

	return GetTeamByID(group.ID, courseID)
}

func BulkCreateTeams(courseID string, groupType string, weekNumber *int, teams []TeamCreateInput) ([]TeamWithMembers, error) {
	db := config.DB
	now := time.Now()
	normalizedGroupType := normalizeTeamGroupType(groupType)
	createdIDs := make([]uint, 0, len(teams))

	err := db.Transaction(func(tx *gorm.DB) error {
		for _, team := range teams {
			group := models.StudentGroup{
				CourseID:  courseID,
				Name:      strings.TrimSpace(team.Name),
				GroupType: normalizedGroupType,
				CreatedAt: now,
			}
			if normalizedGroupType == "temporary" {
				group.WeekNumber = weekNumber
			}

			if err := tx.Create(&group).Error; err != nil {
				return err
			}

			members := make([]models.StudentGroupMember, len(team.MemberIDs))
			for i, sid := range team.MemberIDs {
				members[i] = models.StudentGroupMember{
					GroupID:   group.ID,
					StudentID: sid,
					JoinedAt:  now,
				}
			}
			if err := tx.Create(&members).Error; err != nil {
				return err
			}

			createdIDs = append(createdIDs, group.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	created := make([]TeamWithMembers, 0, len(createdIDs))
	for _, groupID := range createdIDs {
		team, getErr := GetTeamByID(groupID, courseID)
		if getErr != nil {
			return nil, getErr
		}
		created = append(created, *team)
	}

	return created, nil
}

// secureShuffle สลับลำดับ ids แบบสุ่มด้วย Fisher-Yates โดยใช้ crypto/rand
// (ไม่ใช่ math/rand หรือ Math.random ฝั่ง client) เพื่อให้การสุ่มกลุ่มเกิดขึ้น
// และตรวจสอบได้จากฝั่ง server เท่านั้น ไม่พึ่งพาผลลัพธ์ที่ client ส่งมา
func secureShuffle(ids []uint) {
	for i := len(ids) - 1; i > 0; i-- {
		nBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			continue
		}
		j := nBig.Int64()
		ids[i], ids[j] = ids[j], ids[i]
	}
}

// RandomizeTeams สุ่มแบ่งกลุ่มนักศึกษาที่ "ยังไม่ได้เข้ากลุ่ม" ทั้งหมดในรายวิชานี้
// (คำนวณรายชื่อผู้ที่ยังไม่ถูกจัดกลุ่มจากฐานข้อมูลโดยตรง ไม่รับรายชื่อจาก client)
// ออกเป็นกลุ่มละ groupSize คน แล้วสร้างกลุ่มจริงในฐานข้อมูลภายใน transaction เดียว
func RandomizeTeams(courseID string, groupType string, weekNumber *int, groupSize int, namePrefix string) ([]TeamWithMembers, error) {
	normalizedGroupType := normalizeTeamGroupType(groupType)

	enrolledStudentIDs, err := getEnrolledStudentIDs(courseID)
	if err != nil {
		return nil, err
	}
	existingMemberships, err := getExistingGroupMemberships(courseID, normalizedGroupType, weekNumber)
	if err != nil {
		return nil, err
	}

	pool := make([]uint, 0, len(enrolledStudentIDs))
	for studentID := range enrolledStudentIDs {
		if _, alreadyGrouped := existingMemberships[studentID]; !alreadyGrouped {
			pool = append(pool, studentID)
		}
	}
	// เรียงลำดับให้แน่นอนก่อนสุ่ม เพราะลำดับการวน map ใน Go ไม่คงที่
	sort.Slice(pool, func(i, j int) bool { return pool[i] < pool[j] })

	if len(pool) == 0 {
		return []TeamWithMembers{}, nil
	}

	secureShuffle(pool)

	entries := make([]TeamCreateInput, 0, (len(pool)+groupSize-1)/groupSize)
	groupIndex := 1
	for i := 0; i < len(pool); i += groupSize {
		end := i + groupSize
		if end > len(pool) {
			end = len(pool)
		}
		entries = append(entries, TeamCreateInput{
			Name:      fmt.Sprintf("%s %d", namePrefix, groupIndex),
			MemberIDs: pool[i:end],
		})
		groupIndex++
	}

	return BulkCreateTeams(courseID, normalizedGroupType, weekNumber, entries)
}

func UpdateTeam(teamID uint, courseID string, name string, memberIDs *[]uint) (*TeamWithMembers, error) {
	db := config.DB
	var group models.StudentGroup
	if err := db.Where("id = ? AND course_id = ?", teamID, courseID).First(&group).Error; err != nil {
		return nil, err
	}

	if name != "" {
		group.Name = name
		db.Save(&group)
	}

	if memberIDs != nil {
		db.Where("group_id = ?", teamID).Delete(&models.StudentGroupMember{})
		if len(*memberIDs) > 0 {
			now := time.Now()
			newMembers := make([]models.StudentGroupMember, len(*memberIDs))
			for i, sid := range *memberIDs {
				newMembers[i] = models.StudentGroupMember{GroupID: teamID, StudentID: sid, JoinedAt: now}
			}
			db.Create(&newMembers)
		}
	}

	return GetTeamByID(teamID, courseID)
}

func DeleteTeam(teamID uint, courseID string) error {
	db := config.DB
	var group models.StudentGroup
	if err := db.Where("id = ? AND course_id = ?", teamID, courseID).First(&group).Error; err != nil {
		return err
	}
	db.Where("group_id = ?", teamID).Delete(&models.StudentGroupMember{})
	return db.Delete(&group).Error
}

func BulkDeleteTeams(teamIDs []uint, courseID string) (int64, error) {
	db := config.DB
	db.Where("group_id IN ? AND group_id IN (?)",
		teamIDs,
		db.Model(&models.StudentGroup{}).Select("id").Where("course_id = ?", courseID),
	).Delete(&models.StudentGroupMember{})
	result := db.Where("id IN ? AND course_id = ?", teamIDs, courseID).Delete(&models.StudentGroup{})
	return result.RowsAffected, result.Error
}

func AddTeamMember(teamID uint, courseID string, studentID uint) error {
	db := config.DB
	var group models.StudentGroup
	if err := db.Where("id = ? AND course_id = ?", teamID, courseID).First(&group).Error; err != nil {
		return err
	}
	member := models.StudentGroupMember{
		GroupID:   teamID,
		StudentID: studentID,
		JoinedAt:  time.Now(),
	}
	return db.Where("group_id = ? AND student_id = ?", teamID, studentID).
		FirstOrCreate(&member).Error
}

func RemoveTeamMember(teamID uint, courseID string, studentID uint) error {
	db := config.DB
	var group models.StudentGroup
	if err := db.Where("id = ? AND course_id = ?", teamID, courseID).First(&group).Error; err != nil {
		return err
	}
	return db.Where("group_id = ? AND student_id = ?", teamID, studentID).
		Delete(&models.StudentGroupMember{}).Error
}

// ============================================================
// Course Overview helpers
// ============================================================

type CourseOverviewSummary struct {
	TotalStudents           int64   `json:"totalStudents"`
	TotalSections           int64   `json:"totalSections"`
	TotalTAs                int64   `json:"totalTAs"`
	TotalAssignments        int64   `json:"totalAssignments"`
	TotalMaxScore           float64 `json:"totalMaxScore"`
	SubmissionRate          int     `json:"submissionRate"`
	AttendanceRate          int     `json:"attendanceRate"`
	TotalAttendanceSessions int64   `json:"totalAttendanceSessions"`
	AverageScore            float64 `json:"averageScore"`
	Trend                   string  `json:"trend"`
	TrendValue              int     `json:"trendValue"`
}

type OverviewStudentScore struct {
	ID                uint    `json:"id"`
	StudentID         string  `json:"student_id"`
	FullName          string  `json:"full_name"`
	TotalScore        float64 `json:"totalScore"`
	AssignmentsGraded int     `json:"assignmentsGraded"`
	Percentage        int     `json:"percentage"`
}

type OverviewTAActivity struct {
	ID          uint    `json:"id"`
	FullName    string  `json:"full_name"`
	Email       string  `json:"email"`
	Avatar      string  `json:"avatar"`
	GradedCount int     `json:"gradedCount"`
	LastActive  *string `json:"lastActive"`
}

type OverviewAssignmentStat struct {
	ID             uint     `json:"id"`
	Name           string   `json:"name"`
	MaxScore       float64  `json:"max_score"`
	AssignmentType string   `json:"assignment_type"`
	IsScoreVisible bool     `json:"is_score_visible"`
	AvgScore       *float64 `json:"avgScore"`
	ScoredCount    int      `json:"scoredCount"`
	NotScoredCount int      `json:"notScoredCount"`
	SubmittedRate  int      `json:"submittedRate"`
	HasSubItems    bool     `json:"hasSubItems"`
	SubItemsCount  int      `json:"subItemsCount"`
}

type OverviewAssignmentTypeStats struct {
	Count         int     `json:"count"`
	TotalMaxScore float64 `json:"totalMaxScore"`
	TotalScored   int     `json:"totalScored"`
	TotalExpected int     `json:"totalExpected"`
	ProgressRate  int     `json:"progressRate"`
}

type OverviewRecentActivity struct {
	ID          uint    `json:"id"`
	Type        string  `json:"type"`
	Description string  `json:"description"`
	Score       float64 `json:"score"`
	User        *struct {
		ID       uint   `json:"id"`
		FullName string `json:"full_name"`
		Avatar   string `json:"avatar"`
	} `json:"user"`
	Timestamp *string `json:"timestamp"`
}

type CourseOverview struct {
	Summary               CourseOverviewSummary                  `json:"summary"`
	TopStudents           []OverviewStudentScore                 `json:"topStudents"`
	LowPerformers         []OverviewStudentScore                 `json:"lowPerformers"`
	TAActivity            []OverviewTAActivity                   `json:"taActivity"`
	Assignments           []OverviewAssignmentStat               `json:"assignments"`
	AssignmentStatsByType map[string]OverviewAssignmentTypeStats `json:"assignmentStatsByType"`
	RecentActivities      []OverviewRecentActivity               `json:"recentActivities"`
	ScoreDistribution     map[string]int                         `json:"scoreDistribution"`
}

// GetCourseOverview is read-through cached. It is by far the heaviest read in
// the app — six queries, one of which pulls every score in the course with two
// joins, then aggregates in Go — and it is the first thing rendered when a
// course is opened. The payload is identical for every caller (authorisation is
// enforced by RequireCourseAccess before the handler runs), so it is safe to
// share one entry per course.
func GetCourseOverview(courseID string) (*CourseOverview, error) {
	cacheKey := courseOverviewCacheKey(courseID)
	ttl := courseOverviewTTL()

	if ttl > 0 {
		var cached CourseOverview
		if config.CacheGetJSON(cacheKey, &cached) {
			return &cached, nil
		}
	}

	overview, err := buildCourseOverview(courseID)
	if err != nil {
		return nil, err
	}

	if ttl > 0 {
		config.CacheSetJSON(cacheKey, overview, ttl)
	}

	return overview, nil
}

func buildCourseOverview(courseID string) (*CourseOverview, error) {
	db := config.DB

	// ── 1. Basic counts ──────────────────────────────────────────
	var totalSections, totalTAs, totalStudents int64
	db.Model(&models.CourseSection{}).Where("course_id = ?", courseID).Count(&totalSections)
	db.Model(&models.CourseTA{}).Where("course_id = ?", courseID).Count(&totalTAs)
	db.Raw(`
		SELECT COUNT(css.id)
		FROM course_section_students css
		JOIN course_sections cs ON cs.id = css.course_section_id
		WHERE cs.course_id = ?
	`, courseID).Scan(&totalStudents)

	// ── 2. Assignments ────────────────────────────────────────────
	type assignmentRow struct {
		ID             uint    `gorm:"column:id"`
		Name           string  `gorm:"column:name"`
		MaxScore       float64 `gorm:"column:max_score"`
		AssignmentType string  `gorm:"column:assignment_type"`
		IsScoreVisible bool    `gorm:"column:is_score_visible"`
	}
	var assignments []assignmentRow
	db.Raw(`SELECT id, name, max_score, assignment_type, is_score_visible
	        FROM assignments WHERE course_id = ? AND is_active = true
	        ORDER BY created_at DESC`, courseID).Scan(&assignments)

	assignmentIDs := make([]uint, len(assignments))
	for i, a := range assignments {
		assignmentIDs[i] = a.ID
	}

	// Sub-items per assignment
	type subItemRow struct {
		AssignmentID uint    `gorm:"column:assignment_id"`
		MaxScore     float64 `gorm:"column:max_score"`
	}
	var subItems []subItemRow
	if len(assignmentIDs) > 0 {
		db.Raw(`SELECT assignment_id, max_score FROM assignment_sub_items WHERE assignment_id IN ?`, assignmentIDs).Scan(&subItems)
	}
	subItemCountMap := map[uint]int{}
	subItemScoreMap := map[uint]float64{}
	for _, si := range subItems {
		subItemCountMap[si.AssignmentID]++
		subItemScoreMap[si.AssignmentID] += si.MaxScore
	}

	// Effective max score per assignment
	assignmentMaxScoreMap := map[uint]float64{}
	var totalMaxScore float64
	for _, a := range assignments {
		score := a.MaxScore
		if subItemCountMap[a.ID] > 0 {
			score = subItemScoreMap[a.ID]
		}
		assignmentMaxScoreMap[a.ID] = score
		totalMaxScore += score
	}

	// ── 3. All scores ─────────────────────────────────────────────
	type scoreRow struct {
		ID           uint    `gorm:"column:id"`
		AssignmentID uint    `gorm:"column:assignment_id"`
		StudentID    *uint   `gorm:"column:student_id"`
		GroupID      *uint   `gorm:"column:group_id"`
		Score        float64 `gorm:"column:score"`
		GradedBy     *uint   `gorm:"column:graded_by"`
		GradedAt     *string `gorm:"column:graded_at"`
		GraderName   string  `gorm:"column:grader_name"`
		GraderAvatar string  `gorm:"column:grader_avatar"`
		StuID        string  `gorm:"column:stu_id"`
		StuFullName  string  `gorm:"column:stu_full_name"`
	}
	var scores []scoreRow
	if len(assignmentIDs) > 0 {
		db.Raw(`
			SELECT s.id, s.assignment_id, s.student_id, s.group_id, s.score,
			       s.graded_by, s.graded_at,
			       u.full_name as grader_name, u.avatar as grader_avatar,
			       st.student_id as stu_id, st.full_name as stu_full_name
			FROM scores s
			LEFT JOIN users u ON u.id = s.graded_by
			LEFT JOIN students st ON st.id = s.student_id
			WHERE s.assignment_id IN ? AND s.score IS NOT NULL
			ORDER BY s.graded_at DESC
		`, assignmentIDs).Scan(&scores)
	}

	// ── 4. Enrolled students ──────────────────────────────────────
	type enrolledStudent struct {
		ID        uint   `gorm:"column:id"`
		StudentID string `gorm:"column:student_id"`
		FullName  string `gorm:"column:full_name"`
	}
	var enrolledStudents []enrolledStudent
	db.Raw(`
		SELECT DISTINCT s.id, s.student_id, s.full_name
		FROM students s
		JOIN course_section_students css ON css.student_id = s.id
		JOIN course_sections cs ON cs.id = css.course_section_id
		WHERE cs.course_id = ?
	`, courseID).Scan(&enrolledStudents)

	// ── 5. Student score totals ───────────────────────────────────
	studentScoreMap := map[uint]*OverviewStudentScore{}
	for _, s := range enrolledStudents {
		studentScoreMap[s.ID] = &OverviewStudentScore{
			ID:        s.ID,
			StudentID: s.StudentID,
			FullName:  s.FullName,
		}
	}
	for _, sc := range scores {
		if sc.StudentID != nil {
			if data, ok := studentScoreMap[*sc.StudentID]; ok {
				data.TotalScore += sc.Score
				data.AssignmentsGraded++
			}
		}
	}

	// Rank students
	type ranked = OverviewStudentScore
	var rankedStudents []ranked
	for _, v := range studentScoreMap {
		pct := 0
		if totalMaxScore > 0 {
			pct = int((v.TotalScore / totalMaxScore) * 100)
		}
		v.Percentage = pct
		rankedStudents = append(rankedStudents, *v)
	}
	// Sort desc by TotalScore
	for i := 0; i < len(rankedStudents); i++ {
		for j := i + 1; j < len(rankedStudents); j++ {
			if rankedStudents[j].TotalScore > rankedStudents[i].TotalScore {
				rankedStudents[i], rankedStudents[j] = rankedStudents[j], rankedStudents[i]
			}
		}
	}

	// Top 5
	topStudents := []OverviewStudentScore{}
	for _, s := range rankedStudents {
		if s.TotalScore > 0 && len(topStudents) < 5 {
			topStudents = append(topStudents, s)
		}
	}

	// Low performers
	// Get course attention_threshold
	var course models.Course
	db.Select("attention_threshold").Where("id = ?", courseID).First(&course)
	threshold := course.AttentionThreshold
	if threshold == 0 {
		threshold = 60
	}
	lowPerformers := []OverviewStudentScore{}
	// iterate from end (worst performers)
	for i := len(rankedStudents) - 1; i >= 0; i-- {
		s := rankedStudents[i]
		if s.AssignmentsGraded > 0 && s.Percentage < threshold && len(lowPerformers) < 8 {
			lowPerformers = append(lowPerformers, s)
		}
	}

	// ── 6. TA activity ────────────────────────────────────────────
	type taRow struct {
		UserID   uint   `gorm:"column:user_id"`
		FullName string `gorm:"column:full_name"`
		Email    string `gorm:"column:email"`
		Avatar   string `gorm:"column:avatar"`
	}
	var taRows []taRow
	db.Raw(`
		SELECT ct.user_id, u.full_name, u.email, u.avatar
		FROM course_tas ct
		JOIN users u ON u.id = ct.user_id
		WHERE ct.course_id = ?
	`, courseID).Scan(&taRows)

	taIDs := make([]uint, len(taRows))
	for i, t := range taRows {
		taIDs[i] = t.UserID
	}

	type taStatRow struct {
		GradedBy    uint   `gorm:"column:graded_by"`
		GradedCount int    `gorm:"column:graded_count"`
		LastActive  string `gorm:"column:last_active"`
	}
	var taStats []taStatRow
	if len(taIDs) > 0 && len(assignmentIDs) > 0 {
		db.Raw(`
			SELECT graded_by, COUNT(*) as graded_count, MAX(graded_at) as last_active
			FROM scores
			WHERE assignment_id IN ? AND graded_by IN ? AND score IS NOT NULL
			GROUP BY graded_by
		`, assignmentIDs, taIDs).Scan(&taStats)
	}
	taStatMap := map[uint]taStatRow{}
	for _, ts := range taStats {
		taStatMap[ts.GradedBy] = ts
	}

	taActivity := make([]OverviewTAActivity, len(taRows))
	for i, t := range taRows {
		stat := taStatMap[t.UserID]
		var lastActive *string
		if stat.LastActive != "" {
			lastActive = &stat.LastActive
		}
		taActivity[i] = OverviewTAActivity{
			ID:          t.UserID,
			FullName:    t.FullName,
			Email:       t.Email,
			Avatar:      t.Avatar,
			GradedCount: stat.GradedCount,
			LastActive:  lastActive,
		}
	}
	// Sort by gradedCount desc
	for i := 0; i < len(taActivity); i++ {
		for j := i + 1; j < len(taActivity); j++ {
			if taActivity[j].GradedCount > taActivity[i].GradedCount {
				taActivity[i], taActivity[j] = taActivity[j], taActivity[i]
			}
		}
	}

	// ── 7. Per-assignment stats ───────────────────────────────────
	assignmentStats := make([]OverviewAssignmentStat, 0, len(assignments))
	assignmentStatsByType := map[string]OverviewAssignmentTypeStats{}

	for i, a := range assignments {
		if i >= 10 {
			break
		}
		isGroup := a.AssignmentType != "individual" && a.AssignmentType != "assignment" && a.AssignmentType != "quiz"
		maxScore := assignmentMaxScoreMap[a.ID]

		// Scores for this assignment
		var aScores []scoreRow
		for _, sc := range scores {
			if sc.AssignmentID == a.ID {
				aScores = append(aScores, sc)
			}
		}

		var avgScore *float64
		var scoredCount int

		if isGroup {
			groupTotals := map[uint]float64{}
			for _, sc := range aScores {
				if sc.GroupID != nil {
					groupTotals[*sc.GroupID] += sc.Score
				}
			}
			scoredCount = len(groupTotals)
			if scoredCount > 0 {
				sum := 0.0
				for _, v := range groupTotals {
					sum += v
				}
				avg := sum / float64(scoredCount)
				avgScore = &avg
			}
		} else {
			studentTotals := map[uint]float64{}
			for _, sc := range aScores {
				if sc.StudentID != nil {
					studentTotals[*sc.StudentID] += sc.Score
				}
			}
			scoredCount = len(studentTotals)
			if scoredCount > 0 {
				sum := 0.0
				for _, v := range studentTotals {
					sum += v
				}
				avg := sum / float64(scoredCount)
				avgScore = &avg
			}
		}

		notScoredCount := 0
		submittedRate := 0
		if !isGroup {
			notScoredCount = int(totalStudents) - scoredCount
			if notScoredCount < 0 {
				notScoredCount = 0
			}
			if totalStudents > 0 {
				submittedRate = int(float64(scoredCount) / float64(totalStudents) * 100)
			}
		} else {
			if scoredCount > 0 {
				submittedRate = 100
			}
		}

		assignmentStats = append(assignmentStats, OverviewAssignmentStat{
			ID:             a.ID,
			Name:           a.Name,
			MaxScore:       maxScore,
			AssignmentType: a.AssignmentType,
			IsScoreVisible: a.IsScoreVisible,
			AvgScore:       avgScore,
			ScoredCount:    scoredCount,
			NotScoredCount: notScoredCount,
			SubmittedRate:  submittedRate,
			HasSubItems:    subItemCountMap[a.ID] > 0,
			SubItemsCount:  subItemCountMap[a.ID],
		})

		// By type
		typStats := assignmentStatsByType[a.AssignmentType]
		typStats.Count++
		typStats.TotalMaxScore += maxScore
		if isGroup {
			if scoredCount > 0 {
				typStats.TotalScored++
			}
			typStats.TotalExpected++
		} else {
			typStats.TotalScored += scoredCount
			typStats.TotalExpected += int(totalStudents)
		}
		assignmentStatsByType[a.AssignmentType] = typStats
	}

	// Calculate progressRate for each type
	for k, v := range assignmentStatsByType {
		if v.TotalExpected > 0 {
			v.ProgressRate = int(float64(v.TotalScored) / float64(v.TotalExpected) * 100)
		}
		assignmentStatsByType[k] = v
	}

	// ── 8. Submission rate (overall) ──────────────────────────────
	totalExpectedScores := 0
	totalReceivedScores := 0
	for _, a := range assignments {
		isGroup := a.AssignmentType != "individual" && a.AssignmentType != "assignment" && a.AssignmentType != "quiz"
		if !isGroup {
			studentSet := map[uint]bool{}
			for _, sc := range scores {
				if sc.AssignmentID == a.ID && sc.StudentID != nil {
					studentSet[*sc.StudentID] = true
				}
			}
			totalReceivedScores += len(studentSet)
			totalExpectedScores += int(totalStudents)
		}
	}
	submissionRate := 0
	if totalExpectedScores > 0 {
		submissionRate = int(float64(totalReceivedScores) / float64(totalExpectedScores) * 100)
	}

	// ── 9. Attendance ─────────────────────────────────────────────
	type attendanceStat struct {
		TotalSessions int64 `gorm:"column:total_sessions"`
		PresentCount  int64 `gorm:"column:present_count"`
	}
	var attStat attendanceStat
	db.Raw(`
		SELECT COUNT(DISTINCT ats.id) as total_sessions,
		       SUM(CASE WHEN ar.status IN ('present','late') THEN 1 ELSE 0 END) as present_count
		FROM attendance_sessions ats
		LEFT JOIN attendance_records ar ON ats.id = ar.attendance_session_id
		WHERE ats.course_id = ?
	`, courseID).Scan(&attStat)

	attendanceRate := 0
	if attStat.TotalSessions > 0 && totalStudents > 0 {
		attendanceRate = int(float64(attStat.PresentCount) / float64(attStat.TotalSessions*totalStudents) * 100)
	}

	// ── 10. Average score ─────────────────────────────────────────
	var avgScore float64
	gradedStudents := 0
	for _, s := range rankedStudents {
		if s.AssignmentsGraded > 0 {
			avgScore += s.TotalScore
			gradedStudents++
		}
	}
	if gradedStudents > 0 {
		avgScore = float64(int(avgScore/float64(gradedStudents)*10)) / 10
	}

	// ── 11. Score distribution ────────────────────────────────────
	scoreDistribution := map[string]int{
		"excellent": 0, "good": 0, "average": 0, "poor": 0,
	}
	for _, s := range rankedStudents {
		if s.AssignmentsGraded == 0 {
			continue
		}
		switch {
		case s.Percentage >= 80:
			scoreDistribution["excellent"]++
		case s.Percentage >= 60:
			scoreDistribution["good"]++
		case s.Percentage >= 40:
			scoreDistribution["average"]++
		default:
			scoreDistribution["poor"]++
		}
	}

	// ── 12. Recent activities ─────────────────────────────────────
	recentActivities := []OverviewRecentActivity{}
	for i, sc := range scores {
		if i >= 10 {
			break
		}
		desc := "ให้คะแนน"
		if sc.StuFullName != "" {
			desc = "ให้คะแนน " + sc.StuFullName
		} else {
			desc = "ให้คะแนนกลุ่ม"
		}
		// Find assignment name
		for _, a := range assignments {
			if a.ID == sc.AssignmentID {
				desc += " - " + a.Name
				break
			}
		}

		act := OverviewRecentActivity{
			ID:          sc.ID,
			Type:        "score",
			Description: desc,
			Score:       sc.Score,
			Timestamp:   sc.GradedAt,
		}
		if sc.GradedBy != nil && sc.GraderName != "" {
			act.User = &struct {
				ID       uint   `json:"id"`
				FullName string `json:"full_name"`
				Avatar   string `json:"avatar"`
			}{
				ID:       *sc.GradedBy,
				FullName: sc.GraderName,
				Avatar:   sc.GraderAvatar,
			}
		}
		recentActivities = append(recentActivities, act)
	}

	trend := "up"
	if submissionRate <= 40 {
		trend = "down"
	} else if submissionRate <= 70 {
		trend = "stable"
	}

	return &CourseOverview{
		Summary: CourseOverviewSummary{
			TotalStudents:           totalStudents,
			TotalSections:           totalSections,
			TotalTAs:                totalTAs,
			TotalAssignments:        int64(len(assignments)),
			TotalMaxScore:           totalMaxScore,
			SubmissionRate:          submissionRate,
			AttendanceRate:          attendanceRate,
			TotalAttendanceSessions: attStat.TotalSessions,
			AverageScore:            avgScore,
			Trend:                   trend,
			TrendValue:              submissionRate,
		},
		TopStudents:           topStudents,
		LowPerformers:         lowPerformers,
		TAActivity:            taActivity,
		Assignments:           assignmentStats,
		AssignmentStatsByType: assignmentStatsByType,
		RecentActivities:      recentActivities,
		ScoreDistribution:     scoreDistribution,
	}, nil
}

// GetPendingEditRequestCount returns count of pending score edit requests for a course.
// If isInstructor is false (TA), only counts requests by that user.
func GetPendingEditRequestCount(courseID string, userID uint, isInstructor bool) (int64, error) {
	query := `
		SELECT COUNT(ser.id)
		FROM score_edit_requests ser
		JOIN scores s ON s.id = ser.score_id
		JOIN assignments a ON a.id = s.assignment_id
		WHERE a.course_id = ? AND ser.status = 'pending'
	`
	args := []interface{}{courseID}
	if !isInstructor {
		query += " AND ser.requested_by = ?"
		args = append(args, userID)
	}
	var count int64
	err := config.DB.Raw(query, args...).Scan(&count).Error
	return count, err
}
