package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

type submitRequest struct {
	Path    string            `json:"path"`
	Hash    string            `json:"hash"`
	Bytes   *string           `json:"bytes"`
	URL     *string           `json:"url"`
	Headers map[string]string `json:"headers"`
}

type submitResponse struct {
	Path    string `json:"path"`
	Hash    string `json:"hash"`
	Skipped bool   `json:"skipped"`
}

func (s *Server) handleSubmitFile(w http.ResponseWriter, r *http.Request) {
	var body submitRequest
	if err := readJSONLimit(r, &body, submitBodyLimit); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.submitFile(r.Context(), s.roomOf(r), body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) submitFile(ctx context.Context, sb *sandbox.Sandbox, body submitRequest) (submitResponse, error) {
	if strings.TrimSpace(body.Path) == "" {
		return submitResponse{}, simpleError("缺少字符串参数 path")
	}
	rel, err := safeRelative(body.Path)
	if err != nil {
		return submitResponse{}, err
	}
	var expect string
	if strings.TrimSpace(body.Hash) != "" {
		expect, err = parseSHA256(body.Hash)
		if err != nil {
			return submitResponse{}, err
		}
	}
	if body.Bytes != nil && body.URL != nil {
		return submitResponse{}, simpleError("bytes 与 url 互斥")
	}
	if body.Bytes == nil && body.URL == nil {
		return submitResponse{}, simpleError("缺少 bytes 或 url")
	}
	if body.Bytes != nil && len(body.Headers) > 0 {
		return submitResponse{}, simpleError("headers 仅用于 url")
	}
	headers, err := allowlistedHeaders(body.Headers)
	if err != nil {
		return submitResponse{}, err
	}
	if expect != "" && s.sameAndPresent(sb, rel, expect) {
		return submitResponse{Path: rel, Hash: expect, Skipped: true}, nil
	}
	var content []byte
	if body.Bytes != nil {
		content, err = decodeSubmitBytes(*body.Bytes, s.maxFileBytes())
	} else {
		content, err = s.loadAllowed(ctx, *body.URL, headers, true)
	}
	if err != nil {
		return submitResponse{}, err
	}
	actual, err := s.writeSkillFile(sb, rel, content, expect)
	if err != nil {
		return submitResponse{}, err
	}
	return submitResponse{Path: rel, Hash: actual, Skipped: false}, nil
}

func decodeSubmitBytes(s string, limit int) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return []byte{}, nil
	}
	enc := base64.StdEncoding
	if len(s)%4 != 0 {
		enc = base64.RawStdEncoding
	}
	b, err := enc.DecodeString(s)
	if err != nil {
		return nil, simpleError("bytes 不是有效的 base64")
	}
	if len(b) > limit {
		return nil, simpleError("文件过大")
	}
	return b, nil
}
