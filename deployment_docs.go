package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var deploymentDocsClient = &http.Client{
	Timeout:       12 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var docsRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)
var docsSearch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. -]*$`)

func lookupDeploymentDocs(ctx context.Context, client *http.Client, project, ref, path string, offset int) (any, error) {
	endpoint := url.URL{Scheme: "https", Host: "api.github.com"}
	query := url.Values{}
	source := ""
	search := !docsRepository.MatchString(project)
	if search {
		if !docsSearch.MatchString(project) || ref != "" || path != "" || offset != 0 {
			return nil, fmt.Errorf("搜索时请填写项目名；指定版本、文件或偏移量时请使用 GitHub owner/repo")
		}
		endpoint.Path = "/search/repositories"
		query.Set("q", project+" in:name")
		query.Set("per_page", "4")
	} else {
		_, repo, _ := strings.Cut(project, "/")
		if repo == "." || repo == ".." {
			return nil, fmt.Errorf("仓库名称无效")
		}
		endpoint.Path = "/repos/" + project + "/readme"
		sourceRef := "HEAD"
		if ref != "" {
			query.Set("ref", ref)
			sourceRef = ref
		}
		source = "https://github.com/" + project + "/tree/" + url.PathEscape(sourceRef) + "#readme"
		if path != "" {
			parts := strings.Split(path, "/")
			for i, part := range parts {
				if part == "" || part == "." || part == ".." {
					return nil, fmt.Errorf("仓库文件路径无效")
				}
				parts[i] = url.PathEscape(part)
			}
			endpoint.Path = "/repos/" + project + "/contents/" + path
			source = "https://github.com/" + project + "/blob/" + url.PathEscape(sourceRef) + "/" + strings.Join(parts, "/")
		}
	}
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	if !search {
		request.Header.Set("Accept", "application/vnd.github.raw+json")
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("无法连接 GitHub 查询部署资料: %w", err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("GitHub 找不到公开仓库、版本或文件")
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, fmt.Errorf("GitHub 暂时限制查询，请稍后重试")
	default:
		return nil, fmt.Errorf("GitHub 查询失败，HTTP %d", response.StatusCode)
	}
	const maxDocumentBytes = 256 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if search {
		var result struct {
			Items []struct {
				Repository string `json:"full_name"`
				Source     string `json:"html_url"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("解析 GitHub 搜索结果失败: %w", err)
		}
		return result, nil
	}
	// shortcut: cap each document at 256 KiB, increase or stream it if larger deployment docs become common.
	truncated := len(body) > maxDocumentBytes
	if truncated {
		body = body[:maxDocumentBytes]
	}
	if strings.IndexByte(string(body), 0) >= 0 {
		return nil, fmt.Errorf("仓库文件不是纯文本")
	}
	text := []rune(string(body))
	if offset < 0 || offset > len(text) {
		return nil, fmt.Errorf("文档偏移量超出范围")
	}
	end := min(offset+1100, len(text))
	result := map[string]any{"source": source, "text": string(text[offset:end]), "truncated": truncated}
	if end < len(text) {
		result["nextOffset"] = end
	}
	return result, nil
}
