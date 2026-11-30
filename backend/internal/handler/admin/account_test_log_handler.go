package admin

import (
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// accountTestOperator 取发起测试的管理员，存进测试存档。
func accountTestOperator(c *gin.Context) (int64, string) {
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	return subject.UserID, c.GetString(middleware.ContextKeyAuthEmail)
}

// ListTestLogs 列出账号测试存档（手动、批量、定时测试各一行）。
// GET /api/v1/admin/accounts/test-logs
func (h *AccountHandler) ListTestLogs(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	pageSize = min(pageSize, 100)
	filter := service.AccountTestLogFilter{
		AccountName: c.Query("account_name"),
		Model:       c.Query("model"),
		Status:      c.Query("status"),
		Source:      c.Query("source"),
		Operator:    c.Query("operator"),
		Page:        page,
		PageSize:    pageSize,
	}
	if v := c.Query("account_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			response.BadRequest(c, "Invalid account_id")
			return
		}
		filter.AccountID = id
	}
	for key, dst := range map[string]**time.Time{"start_time": &filter.StartTime, "end_time": &filter.EndTime} {
		v := c.Query(key)
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.BadRequest(c, "Invalid "+key)
			return
		}
		*dst = &t
	}
	items, total, err := h.accountTestService.ListTestLogs(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, total, page, pageSize)
}
