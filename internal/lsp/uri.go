package lsp

import (
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
)

// PathToURI 把本机路径转成 file:// URI。Windows 上 "D:\x\y" 必须变成
// "file:///D:/x/y"；盘符前的斜杠和 URL 转义都不能少，否则 jdtls 找不到文件。
func PathToURI(path string) string {
	p := filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
	}
	u := &url.URL{Scheme: "file", Path: p}
	return u.String()
}

// URIToPath 是 PathToURI 的逆：解码 %20 之类，并在 Windows 上去掉盘符前的斜杠。
func URIToPath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	p := u.Path
	if u.Host != "" && u.Host != "localhost" {
		p = "//" + u.Host + p // UNC 路径
	}
	if runtime.GOOS == "windows" {
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
	}
	return filepath.FromSlash(p), nil
}
