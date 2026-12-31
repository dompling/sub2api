package codebuddy

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// WorkBuddy 桌面端 5.13.x+ 在第一方通道上携带一组设备标识头（见
// main/server.js 的 device-report 出站头提供者）：
//   - X-Device-Id / X-Channel-Device-Id：同值小写 UUID v4
//   - X-Device-Name：经 encodeURIComponent 编码的设备名（≤ 64 字符）
//   - X-Client-Platform-Version：<os>/<ver>，例如 macos/15.6
//
// 这些头只在登录发起授权（/auth/state）与设备上报路径出现；对话与刷新
// 只带 X-Client-* 身份头。空值一律省略，绝不伪造。

// DevicePlatformVersion 返回当前生效的设备平台版本串，默认 macos/15.6。
// 支持 WORKBUDDY_DEVICE_PLATFORM_VERSION 覆盖。
func DevicePlatformVersion() string {
	if v := sanitizeHeaderToken(os.Getenv("WORKBUDDY_DEVICE_PLATFORM_VERSION")); v != "" {
		return v
	}
	if strings.EqualFold(ClientPlatform(), "windows") {
		return "windows/11"
	}
	return "macos/15.6"
}

// ClientPlatform 返回 X-Client-Platform 的取值，默认 macos。
func ClientPlatform() string {
	if v := sanitizeHeaderToken(os.Getenv("WORKBUDDY_CLIENT_PLATFORM")); v != "" {
		return v
	}
	return "macos"
}

// DeviceName 返回设备名（已按 encodeURIComponent 编码、截断 64 字符）。
func DeviceName(deviceID string) string {
	raw := deriveDeviceName(deviceID)
	if len(raw) > 64 {
		raw = raw[:64]
	}
	encoded := url.QueryEscape(raw)
	// encodeURIComponent 用 %20 而不是 +，两者语义一致但官方客户端是 %20。
	return strings.ReplaceAll(encoded, "+", "%20")
}

// deriveDeviceName 按设备标识确定性派生一个 macOS 机型名。
func deriveDeviceName(deviceID string) string {
	models := []string{
		"MacBook Pro", "MacBook Air", "Mac mini", "Mac Studio",
		"MacBook Pro 14-inch", "MacBook Pro 16-inch",
	}
	sum := sha256.Sum256([]byte("sub2api-workbuddy-device-name:" + deviceID))
	return models[int(sum[0])%len(models)]
}

// NewDeviceID 生成一个新的小写 UUID v4 设备标识。
func NewDeviceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return formatUUID(b)
}

// DeriveDeviceID 由稳定种子（通常是账号 uid）确定性派生小写 UUID v4 设备标识。
func DeriveDeviceID(seed string) string {
	if strings.TrimSpace(seed) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("sub2api-workbuddy-device-id:" + seed))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

// ResolveDeviceID 返回账号应使用的设备标识：优先用已落盘的 credentials["device_id"]，
// 其次环境变量 WORKBUDDY_DEVICE_ID，最后按 uid 确定性派生。
func ResolveDeviceID(stored, uid string) string {
	if v := normalizeUUID(stored); v != "" {
		return v
	}
	if v := normalizeUUID(os.Getenv("WORKBUDDY_DEVICE_ID")); v != "" {
		return v
	}
	return DeriveDeviceID(strings.TrimSpace(uid))
}

func formatUUID(b [16]byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// normalizeUUID 接受 36 位 UUID（大小写皆可），统一转小写；非法值返回空。
func normalizeUUID(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if len(v) != 36 {
		return ""
	}
	for i, r := range v {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return ""
			}
		default:
			isDigit := r >= '0' && r <= '9'
			isHexLetter := r >= 'a' && r <= 'f'
			if !isDigit && !isHexLetter {
				return ""
			}
		}
	}
	return v
}

// ApplyDeviceHeaders 给登录发起授权（/auth/state）路径补桌面端设备标识头。
func ApplyDeviceHeaders(h http.Header, deviceID string) {
	id := normalizeUUID(deviceID)
	if id == "" {
		return
	}
	h.Set("X-Device-Id", id)
	h.Set("X-Channel-Device-Id", id)
	h.Set("X-Device-Name", DeviceName(id))
	h.Set("X-Client-Platform-Version", DevicePlatformVersion())
}

// processDeviceID 是进程级的稳定设备标识，等价于官方桌面端 getStableDeviceId
// 持久化的那个小写 UUID。首次调用时生成，之后进程内固定。
var processDeviceID struct {
	once sync.Once
	id   string
}

// ProcessDeviceID 返回本进程使用的设备标识：优先 WORKBUDDY_DEVICE_ID，否则用进程内
// 生成一次的稳定 UUID v4。
func ProcessDeviceID() string {
	processDeviceID.once.Do(func() {
		if v := normalizeUUID(os.Getenv("WORKBUDDY_DEVICE_ID")); v != "" {
			processDeviceID.id = v
			return
		}
		processDeviceID.id = NewDeviceID()
	})
	return processDeviceID.id
}

// DeviceTokenFrom 返回可用于 X-Device-Token 的值（无则空，绝不伪造）。
// 优先账号 credentials["device_token"]，其次环境变量 WORKBUDDY_DEVICE_TOKEN。
func DeviceTokenFrom(credentialDeviceToken string) string {
	if v := sanitizeHeaderValue(credentialDeviceToken); v != "" {
		return v
	}
	return sanitizeHeaderValue(os.Getenv("WORKBUDDY_DEVICE_TOKEN"))
}

// ApplyDeviceToken 在拿到设备令牌时附带 X-Device-Token；空值不设置该头。
func ApplyDeviceToken(h http.Header, deviceToken string) {
	if v := sanitizeHeaderValue(deviceToken); v != "" {
		h.Set("X-Device-Token", v)
	}
}
