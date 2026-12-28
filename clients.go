// 管理客户端标识、分享入口和不同应用的订阅唤起协议。
package main

import (
	"encoding/base64"
	"net/url"
	"strings"
)

const (
	meta    = "android"
	rocket  = "ios"
	ng      = "v2rayng"
	stash   = "stash"
	generic = "generic"
)

var platforms = map[string]bool{"auto": true, "windows": true, "mac": true, meta: true, rocket: true, ng: true, stash: true, generic: true}

// 只有 Mihomo 客户端能以独立代理集的方式定期刷新节点。
func usesProvider(client string) bool {
	return client == meta || client == "windows" || client == "mac"
}

// 节点链接类客户端使用文本扩展名，其他客户端使用 YAML。
func extension(client string) string {
	switch client {
	case ng, rocket, generic:
		return ".txt"
	}
	return ".yaml"
}

// 保留旧版 Android 直扫路径。其他应用显式标明格式，禁止猜测客户端。
func importPath(token, client string) string {
	if client == meta {
		return "/import/" + token + ".yaml"
	}
	return "/import/" + client + "/" + token + extension(client)
}

// 解析时同时校验客户端、路径层级和文件扩展名。
func parseImport(path string) (string, string, bool) {
	raw := strings.TrimPrefix(path, "/import/")
	client, filename, typed := strings.Cut(raw, "/")
	if !typed {
		client, filename = meta, raw
	}
	if !platforms[client] || client == "auto" || strings.Contains(filename, "/") {
		return "", "", false
	}
	token, ok := strings.CutSuffix(filename, extension(client))
	return client, token, ok && len(token) > 0
}

// 同时给出可复制的 HTTPS 地址、应用内扫码内容和网页一键导入地址。
func delivery(client, addr string) obj {
	encoded := url.QueryEscape(addr)
	var install string
	payload := addr
	switch client {
	case rocket:
		payload = "sub://" + base64.StdEncoding.EncodeToString([]byte(addr))
		install = "shadowrocket://add/" + payload
	case ng:
		install = "v2rayng://install-config/?url=" + encoded
	case stash:
		install = "stash://install-config?url=" + encoded
	case "windows", "mac", meta:
		install = "clash://install-config?url=" + encoded + "&name=NodeHub"
	}
	return obj{"url": addr, "qr": qrData(payload), "install": install}
}

// 未启用提取码时，按授权范围生成格式。固定客户端不能请求另一种格式。
func (h *hub) directOptions(out obj, token, platform, pin string) {
	if !allowDirect(platform, pin) {
		return
	}
	choices := map[string]obj{}
	for c := range platforms {
		if c != "auto" && (platform == "auto" || platform == c) {
			choices[c] = delivery(c, h.origin+importPath(token, c))
		}
	}
	selected := platform
	if selected == "auto" {
		selected = meta
	}
	out["formats"] = choices
	out["directURL"] = choices[selected]["url"]
	out["qr"] = choices[selected]["qr"]
}

// 原始节点链接含有个人凭据，只有兑换成功后才展示对应节点的二维码。
func nodeCards(text string) []obj {
	cards := []obj{}
	for _, line := range strings.Split(text, "\n") {
		name := "Reality"
		if strings.HasPrefix(line, "ss://") {
			name = "SS2022"
		} else if !strings.HasPrefix(line, "vless://") {
			continue
		}
		cards = append(cards, obj{"name": name, "url": line, "qr": qrData(line)})
	}
	return cards
}
