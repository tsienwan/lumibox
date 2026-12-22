package gateway

import (
	"net/http"
	"strconv"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/settings"
)

// shareInPath 是手机系统“分享”菜单把文件交过来的地址。文件由浏览器里的 service worker（web/public/sw.js）接住，不会发到这里。
const shareInPath = "/@share-in"

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

// handleManifest 返回“添加到主屏幕”用的应用说明。里面有站点名和图标，所以只给登录了的人；
// 页面也只在登录之后才带上它的地址，登录页上看不出背后是什么系统。
func (s *Server) handleManifest(w http.ResponseWriter, _ *http.Request, _ *auth.User) error {
	name := s.Settings.Site().Title
	if name == "" {
		name = "Lumibox"
	}
	icons := []manifestIcon{}
	if v := s.Settings.LogoVersion(); v > 0 {
		size := strconv.Itoa(settings.LogoSize)
		icons = append(icons, manifestIcon{"/api/v1/site/logo?v=" + strconv.FormatInt(v, 36), size + "x" + size, "image/png", "any"})
	} else {
		for _, purpose := range []string{"any", "maskable"} {
			for _, size := range []string{"192", "512"} {
				icons = append(icons, manifestIcon{"/icon-" + size + ".png", size + "x" + size, "image/png", purpose})
			}
		}
	}
	return writeJSON(w, map[string]any{
		"id": "/", "name": name, "short_name": name, "start_url": "/", "scope": "/", "display": "standalone",
		"background_color": "#0b0d14", "theme_color": "#0b0d14", "icons": icons,
		// 只登记文件：分享一段文字或一个网址时，系统菜单里不出现它。
		"share_target": map[string]any{
			"action": shareInPath, "method": "POST", "enctype": "multipart/form-data",
			"params": map[string]any{"files": []map[string]any{{"name": "files", "accept": []string{"*/*"}}}},
		},
	})
}
