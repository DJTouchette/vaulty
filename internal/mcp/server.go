package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
)

// protocolVersion is offered to a client that asks for one we do not know.
const protocolVersion = "2025-11-25"

// protocolVersions are the versions the server speaks. The value says whether
// the version lets a server ask the user a question (elicitation).
var protocolVersions = map[string]bool{
	"2024-11-05": false,
	"2025-03-26": false,
	"2025-06-18": true,
	"2025-11-25": true,
}

// JSONRPCRequest is a JSON-RPC 2.0 request.
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCResponse is a JSON-RPC 2.0 response.
type JSONRPCResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *RPCError `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server is an MCP server that communicates over stdio.
type Server struct {
	handler   *Handler
	resources *ResourceHandler
	reader    io.Reader
	writer    io.Writer

	lines   chan []byte // messages from the client, in order
	pending [][]byte    // messages set aside while waiting for the user
	canAsk  bool        // the client can put a question to the user
	askID   int
	current any // ID of the request being handled
}

// NewServer creates a new MCP server.
func NewServer(handler *Handler, resources *ResourceHandler, reader io.Reader, writer io.Writer) *Server {
	s := &Server{
		handler:   handler,
		resources: resources,
		reader:    reader,
		writer:    writer,
	}
	handler.confirm = s.ask
	handler.during = s.during
	return s
}

// Run reads JSON-RPC requests from stdin and writes responses to stdout.
func (s *Server) Run() error {
	s.lines = make(chan []byte)
	var readErr error
	go func() {
		defer close(s.lines)
		r := bufio.NewReader(s.reader)
		for {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				s.lines <- line
			}
			if err != nil {
				if err != io.EOF {
					readErr = err
				}
				return
			}
		}
	}()

	for {
		if len(s.pending) > 0 {
			line := s.pending[0]
			s.pending = s.pending[1:]
			s.handleLine(line)
			continue
		}
		line, ok := <-s.lines
		if !ok {
			return readErr
		}
		s.handleLine(line)
	}
}

func (s *Server) handleLine(line []byte) {
	var req JSONRPCRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeError(nil, -32700, "parse error: "+err.Error())
		return
	}
	// Notifications, and answers to questions nobody is waiting for any more,
	// get no response.
	if req.ID == nil || req.Method == "" {
		return
	}
	if req.Method != "ping" {
		s.current = req.ID
	}
	s.write(s.dispatch(req))
}

func (s *Server) dispatch(req JSONRPCRequest) *JSONRPCResponse {
	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "ping":
		return &JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return s.handleToolsList(req)
	case "tools/call":
		return s.handleToolsCall(req)
	case "resources/list":
		return s.handleResourcesList(req)
	case "resources/read":
		return s.handleResourcesRead(req)
	default:
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func (s *Server) handleInitialize(req JSONRPCRequest) *JSONRPCResponse {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Elicitation map[string]json.RawMessage `json:"elicitation"`
		} `json:"capabilities"`
	}
	json.Unmarshal(req.Params, &params) // what is missing or malformed counts as not offered
	version := params.ProtocolVersion
	elicits, known := protocolVersions[version]
	if !known {
		version, elicits = protocolVersion, protocolVersions[protocolVersion]
	}
	// An empty capability means forms. A client offering only other modes
	// cannot show one.
	caps := params.Capabilities.Elicitation
	_, form := caps["form"]
	s.canAsk = elicits && caps != nil && (form || len(caps) == 0)

	return &JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools":     map[string]any{},
				"resources": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "vaulty",
				"version": "0.1.0",
			},
		},
	}
}

func (s *Server) handleToolsList(req JSONRPCRequest) *JSONRPCResponse {
	return &JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"tools": toolDefinitions(),
		},
	}
}

func (s *Server) handleToolsCall(req JSONRPCRequest) *JSONRPCResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32602, Message: "invalid params: " + err.Error()},
		}
	}

	result, err := s.handler.HandleToolCall(params.Name, params.Arguments)
	if err != nil {
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "Error: " + err.Error()},
				},
				"isError": true,
			},
		}
	}

	return &JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": result},
			},
		},
	}
}

func (s *Server) handleResourcesList(req JSONRPCRequest) *JSONRPCResponse {
	resources := s.resources.ListResources()

	resourceMaps := make([]map[string]any, len(resources))
	for i, r := range resources {
		resourceMaps[i] = map[string]any{
			"uri":         r.URI,
			"name":        r.Name,
			"description": r.Description,
			"mimeType":    r.MimeType,
		}
	}

	return &JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"resources": resourceMaps,
		},
	}
}

func (s *Server) handleResourcesRead(req JSONRPCRequest) *JSONRPCResponse {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32602, Message: "invalid params: " + err.Error()},
		}
	}

	content, err := s.resources.ReadResource(params.URI)
	if err != nil {
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32602, Message: err.Error()},
		}
	}

	return &JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"contents": []map[string]any{
				{
					"uri":  params.URI,
					"text": content,
				},
			},
		},
	}
}

func (s *Server) write(msg any) {
	data, err := json.Marshal(msg)
	if err != nil {
		log.Printf("error marshaling message: %v", err)
		return
	}
	fmt.Fprintf(s.writer, "%s\n", data)
}

func (s *Server) writeError(id any, code int, message string) {
	s.write(&JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: message},
	})
}
