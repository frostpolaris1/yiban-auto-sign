package router

// 公开声明面：GET /site-meta。
//
// 为什么公开：读者正是没登录的人——钓鱼短信到达时，受害者手里没有会话；
// 「哪个域名是官方的、收费即诈骗、去哪举报」必须在站外可查。
// 内容与邮件页脚同源（配置三键），只是 JSON 形态，供页面与脚本消费。
//
// 为什么不进契约：与 /terms、/robots.txt 同理——站外声明不依赖契约生成物；
// 形状在此定型，契约侧不需要为一个只读公告扩 OpenAPI 面。
//
// 复用：New 装配期调 newSiteMetaResponse；serveSiteMeta 只做回写。

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/frostpolaris1/yiban-auto-sign/server/internal/entry/http/respond"
)

// siteMetaNotice 是防诈骗公告的固定文案。
// 固定，不受 YIBAN_SERVICE_FREE 影响：关掉免费声明不等于允许收费，
// 「收费均为诈骗」是平台立场，不是开关。
const siteMetaNotice = "本服务永久免费；任何收费均为诈骗；官方不会索要密码"

// siteMetaResponse 是 GET /site-meta 的 JSON 形状。
// OfficialDomains 空时序列化为 []：声明端点不得回 null，
// 读者（页面与脚本）无需为「未配置」写分支。
type siteMetaResponse struct {
	OfficialDomains []string `json:"official_domains"`
	Free            bool     `json:"free"`
	ReportContact   string   `json:"report_contact"`
	Notice          string   `json:"notice"`
}

// newSiteMetaResponse 在装配期定型声明载荷：nil 域名表归一为空切片。
func newSiteMetaResponse(domains []string, reportContact string, serviceFree bool) siteMetaResponse {
	if domains == nil {
		domains = []string{}
	}
	return siteMetaResponse{
		OfficialDomains: domains,
		Free:            serviceFree,
		ReportContact:   reportContact,
		Notice:          siteMetaNotice,
	}
}

// serveSiteMeta 回启动期定型的声明载荷。GET 无副作用，不需 CSRF。
func (s *server) serveSiteMeta(c *gin.Context) {
	respond.JSON(c.Writer, http.StatusOK, s.siteMeta)
}
