package apiserver

import "context"

type pathParams struct {
	Path string `json:"path"`
}

func (s *Server) lspMethods() map[string]method {
	return map[string]method{
		"lsp.start": {fn: handle(s.lspStart), mutates: true},
	}
}

func (s *Server) lspStart(ctx context.Context, _ *callContext, p pathParams) (empty, error) {
	s.ws.LSPStart(ctx, p.Path)
	return empty{}, nil
}
