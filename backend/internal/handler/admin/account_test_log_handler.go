package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

// accountTestOperator 取发起测试的管理员，存进测试存档。
func accountTestOperator(c *gin.Context) (int64, string) {
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	return subject.UserID, c.GetString(middleware.ContextKeyAuthEmail)
}
