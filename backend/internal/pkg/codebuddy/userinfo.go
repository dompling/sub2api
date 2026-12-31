package codebuddy

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// BuildUserinfoHeader 生成官方桌面端对话请求的 X-Userinfo 头：
// {"uin":"<uid>","owner_uin":"<enterpriseId>","token_source":"bearer"} 的 Base64。
// 个人号没有 enterpriseId 时省略 owner_uin。uid 为空返回空串（不设置该头）。
func BuildUserinfoHeader(uid, enterpriseID string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return ""
	}
	payload := map[string]string{
		"uin":          uid,
		"token_source": "bearer",
	}
	if eid := strings.TrimSpace(enterpriseID); eid != "" {
		payload["owner_uin"] = eid
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}
