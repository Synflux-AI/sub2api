package handler

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// responseModelCheckExhausted 处理「最后一次失败来自后置校验」的账号池耗尽：所有尝试过的账号
// 都返回了与请求不一致的模型。返回配置的拦截状态码与提示，ok=false 表示不是后置校验，
// 调用方继续走原有耗尽逻辑。上游并没有报错，ops 记录不带上游状态码。
func responseModelCheckExhausted(c *gin.Context, failoverErr *service.UpstreamFailoverError) (status int, message string, ok bool) {
	if !failoverErr.IsResponseModelCheckFailure() {
		return 0, "", false
	}
	status = failoverErr.ClientStatusCode
	message = strings.TrimSpace(failoverErr.ClientMessage)
	if status < 400 || status > 599 || message == "" {
		status, message = service.ResponseModelCheckBlockStatusAndMessage()
	}
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	service.SetOpsUpstreamError(c, 0, message, "")
	return status, message, true
}
