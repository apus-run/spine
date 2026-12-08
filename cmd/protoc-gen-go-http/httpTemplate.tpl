{{$svrType := .ServiceType}}
{{$svrName := .ServiceName}}

{{- range .MethodSets}}
const Operation{{$svrType}}{{.OriginalName}} = "/{{$svrName}}/{{.OriginalName}}"
{{- end}}

type {{.ServiceType}}HTTPServer interface {
{{- range .MethodSets}}
	{{- if ne .Comment ""}}
	{{.Comment}}
	{{- end}}
	{{- if .ClientStreaming}}
	{{.Name}}({{$svrType}}_{{.Name}}Server) error
	{{- else if .ServerStreaming}}
	{{.Name}}(*{{.Request}}, {{$svrType}}_{{.Name}}Server) error
	{{- else}}
	{{.Name}}(context.Context, *{{.Request}}) (*{{.Reply}}, error)
	{{- end}}
{{- end}}
}

func Register{{$svrType}}HTTPServer(s *http.Server, srv {{$svrType}}HTTPServer) {
	r := s.Route("/")
	{{- range .Methods}}
	r.HandleBindings({{printf "%q" .RegisterMethod}}, {{printf "%q" .Path}}, http.RouteBinding{
		Template: {{printf "%q" .PathTemplate}},
		{{- if .Action}}
		Action: {{printf "%q" .Action}},
		{{- end}}
		{{- if .Vars}}
		Bindings: []http.PathBinding{
			{{- range .Vars}}
			{Field: {{printf "%q" .Field}}, Segments: {{printf "%#v" .Segments}}, Wildcards: {{printf "%#v" .Wildcards}}},
			{{- end}}
		},
		{{- end}}
		Handler: _{{$svrType}}_{{.Name}}{{.Num}}_HTTP_Handler(srv),
	})
	{{- end}}
}

{{range .MethodSets}}
{{- if or .ClientStreaming .ServerStreaming}}
type {{$svrType}}_{{.Name}}HTTPServer struct {
	http.ServerStream
}

func (x *{{$svrType}}_{{.Name}}HTTPServer) SendMsg(value interface{}) error {
 m, ok := value.(*{{.Reply}})
 if !ok || m == nil { return fmt.Errorf("expected *{{.Reply}}, got %T", value) }
 return x.ServerStream.SendMsg({{if .ResponseBodyJSON}}http.FieldBody(m, {{printf "%q" .ResponseBodyField}}){{else}}m{{.ResponseBody}}{{end}})
}

{{- if .ClientStreaming}}
func (x *{{$svrType}}_{{.Name}}HTTPServer) RecvMsg(value interface{}) error {
 m, ok := value.(*{{.Request}})
 if !ok || m == nil { return fmt.Errorf("expected *{{.Request}}, got %T", value) }
 return x.ServerStream.Recv(m)
}
{{- end}}

{{- if .ServerStreaming}}
func (x *{{$svrType}}_{{.Name}}HTTPServer) Send(m *{{.Reply}}) error {
	return x.ServerStream.Send({{if .ResponseBodyJSON}}http.FieldBody(m, {{printf "%q" .ResponseBodyField}}){{else}}m{{.ResponseBody}}{{end}})
}
{{- end}}

{{- if .ClientStreaming}}
func (x *{{$svrType}}_{{.Name}}HTTPServer) Recv() (*{{.Request}}, error) {
	m := new({{.Request}})
	if err := x.ServerStream.Recv(m); err != nil {
		return nil, err
	}
	return m, nil
}
{{- end}}

{{- if and .ClientStreaming (not .ServerStreaming)}}
func (x *{{$svrType}}_{{.Name}}HTTPServer) SendAndClose(m *{{.Reply}}) error {
	return x.ServerStream.SendAndClose({{if .ResponseBodyJSON}}http.FieldBody(m, {{printf "%q" .ResponseBodyField}}){{else}}m{{.ResponseBody}}{{end}})
}
{{- end}}
{{- end}}
{{end}}

{{range .Methods}}
func _{{$svrType}}_{{.Name}}{{.Num}}_HTTP_Handler(srv {{$svrType}}HTTPServer) func(ctx http.Context) error {
	return func(ctx http.Context) error {
		{{- if .ClientStreaming}}
		stream, err := http.NewWebSocketServerStream(ctx{{if .BodyMessage}}, http.WithStreamBodyField({{printf "%q" .BodyField}}){{end}})
		if err != nil {
			return err
		}
		http.SetOperation(ctx,Operation{{$svrType}}{{.OriginalName}})
		h := ctx.Middleware(func(ctx context.Context, req interface{}) (interface{}, error) {
			stream.SetContext(ctx)
			return nil, srv.{{.Name}}(&{{$svrType}}_{{.Name}}HTTPServer{ServerStream: stream})
		})
		_, err = h(ctx, nil)
		return stream.Close(err)
		{{- else if .ServerStreaming}}
		var in {{.Request}}
		{{- if .HasBody}}
		if err := ctx.Bind({{if .BodyJSON}}http.FieldBody(&in, {{printf "%q" .BodyField}}){{else}}&in{{.Body}}{{end}}); err != nil {
			return err
		}
		{{- end}}
		{{- if not .HasBody}}
		if err := ctx.BindQuery(&in); err != nil {
			return err
		}
		{{- else if ne .BodyField "*"}}
		if err := ctx.BindQuery(&in); err != nil {
			return err
		}
		{{- end}}
		{{- if .HasVars}}
		{{template "bindPath" .}}
		{{- end}}
		stream := http.NewServerSentEventServerStream(ctx)
		http.SetOperation(ctx,Operation{{$svrType}}{{.OriginalName}})
		h := ctx.Middleware(func(ctx context.Context, req interface{}) (interface{}, error) {
			stream.SetContext(ctx)
			return nil, srv.{{.Name}}(req.(*{{.Request}}), &{{$svrType}}_{{.Name}}HTTPServer{ServerStream: stream})
		})
		_, err := h(ctx, &in)
		return stream.Close(err)
		{{- else}}
		var in {{.Request}}
		{{- if .HasBody}}
		if err := ctx.Bind({{if .BodyJSON}}http.FieldBody(&in, {{printf "%q" .BodyField}}){{else}}&in{{.Body}}{{end}}); err != nil {
			return err
		}
		{{- end}}
		{{- if not .HasBody}}
		if err := ctx.BindQuery(&in); err != nil {
			return err
		}
		{{- else if ne .BodyField "*"}}
		if err := ctx.BindQuery(&in); err != nil {
			return err
		}
		{{- end}}
		{{- if .HasVars}}
		{{template "bindPath" .}}
		{{- end}}
		http.SetOperation(ctx,Operation{{$svrType}}{{.OriginalName}})
		h := ctx.Middleware(func(ctx context.Context, req interface{}) (interface{}, error) {
			return srv.{{.Name}}(ctx, req.(*{{.Request}}))
		})
		out, err := h(ctx, &in)
		if err != nil {
			return err
		}
		reply := out.(*{{.Reply}})
		{{- if or .ReplyHTTPBody .ResponseBodyHTTPBody}}
		return ctx.Blob(200, http.BodyContentType(reply{{.ResponseBody}}), reply{{.ResponseBody}}.GetData())
		{{- else}}
		return ctx.Result(200, {{if .ResponseBodyJSON}}http.FieldBody(reply, {{printf "%q" .ResponseBodyField}}){{else}}reply{{.ResponseBody}}{{end}})
		{{- end}}
		{{- end}}
	}
}
{{end}}

type {{.ServiceType}}HTTPClient interface {
{{- range .MethodSets}}
	{{- if ne .Comment ""}}
	{{.Comment}}
	{{- end}}
	{{- if .ClientStreaming}}
	{{.Name}}(ctx context.Context, opts ...http.CallOption) ({{$svrType}}_{{.Name}}Client, error)
	{{- else if .ServerStreaming}}
	{{.Name}}(ctx context.Context, req *{{.Request}}, opts ...http.CallOption) ({{$svrType}}_{{.Name}}Client, error)
	{{- else}}
	{{.Name}}(ctx context.Context, req *{{.Request}}, opts ...http.CallOption) (rsp *{{.Reply}}, err error)
	{{- end}}
{{- end}}
}

type {{.ServiceType}}HTTPClientImpl struct{
	cc *http.Client
}

func New{{.ServiceType}}HTTPClient (client *http.Client) {{.ServiceType}}HTTPClient {
	return &{{.ServiceType}}HTTPClientImpl{client}
}

{{range .MethodSets}}
{{- if or .ClientStreaming .ServerStreaming}}
type {{$svrType}}_{{.Name}}HTTPClient struct {
	http.ClientStream
	{{- if .ClientStreaming}}
 mu sync.Mutex
	ctx context.Context
	cc *http.Client
	pattern string
	opts []http.CallOption
	{{- end}}
}

{{- if .ClientStreaming}}
func (x *{{$svrType}}_{{.Name}}HTTPClient) open(m *{{.Request}}) error {
 x.mu.Lock()
 defer x.mu.Unlock()
	if x.ClientStream != nil {
		return nil
	}
 {{- if .StreamNeedsRequest}}
 if m == nil { return fmt.Errorf("send the initial request before opening a parameterized stream") }
 {{- end}}
	{{- if .BodyHTTPBody}}
 contentType := http.BodyContentType(nil)
 if m != nil { contentType = http.BodyContentType(m{{.Body}}) }
	opts := append([]http.CallOption{
		http.ContentType(contentType),
	}, x.opts...)
	{{- else}}
	opts := x.opts
	{{- end}}
	{{- if .HasBody}}
		{{- if or (eq .BodyField "*") (eq .BodyField "")}}
	path := http.BuildPath(x.pattern, m)
		{{- else}}
	path := http.BuildPath(x.pattern, m, http.WithQueryParams(), http.WithOmitFields({{printf "%q" .BodyQueryName}}))
		{{- end}}
	{{- else}}
	path := http.BuildPath(x.pattern, m, http.WithQueryParams())
	{{- end}}
	stream, err := x.cc.WebSocket(x.ctx, path, opts...)
	if err != nil {
		return err
	}
	x.ClientStream = stream
	return nil
}

func (x *{{$svrType}}_{{.Name}}HTTPClient) Context() context.Context { return x.ctx }

func (x *{{$svrType}}_{{.Name}}HTTPClient) Header() (metadata.MD, error) {
 x.mu.Lock()
 stream := x.ClientStream
 x.mu.Unlock()
 if stream == nil { return nil, fmt.Errorf("send the initial request before requesting headers") }
 return stream.Header()
}

func (x *{{$svrType}}_{{.Name}}HTTPClient) Trailer() metadata.MD {
 x.mu.Lock()
 stream := x.ClientStream
 x.mu.Unlock()
 if stream == nil { return nil }
 return stream.Trailer()
}

func (x *{{$svrType}}_{{.Name}}HTTPClient) SendMsg(value interface{}) error {
 m, ok := value.(*{{.Request}})
 if !ok || m == nil { return fmt.Errorf("expected *{{.Request}}, got %T", value) }
 return x.Send(m)
}

func (x *{{$svrType}}_{{.Name}}HTTPClient) CloseSend() error {
	if err := x.open(nil); err != nil {
		return err
	}
	return x.ClientStream.CloseSend()
}

func (x *{{$svrType}}_{{.Name}}HTTPClient) Send(m *{{.Request}}) error {
 if m == nil { return fmt.Errorf("cannot send a nil request") }
	if err := x.open(m); err != nil {
		return err
	}
	return x.ClientStream.Send(m{{if .BodyMessage}}{{.Body}}{{end}})
}
{{- end}}

func (x *{{$svrType}}_{{.Name}}HTTPClient) RecvMsg(value interface{}) error {
 m, ok := value.(*{{.Reply}})
 if !ok || m == nil { return fmt.Errorf("expected *{{.Reply}}, got %T", value) }
 {{- if .ClientStreaming}}
 if err := x.open(nil); err != nil { return err }
 {{- end}}
 return x.ClientStream.Recv({{if .ResponseBodyJSON}}http.FieldBody(m, {{printf "%q" .ResponseBodyField}}){{else if .ResponseBody}}&m{{.ResponseBody}}{{else}}m{{end}})
}

{{- if .ServerStreaming}}
func (x *{{$svrType}}_{{.Name}}HTTPClient) Recv() (*{{.Reply}}, error) {
	{{- if .ClientStreaming}}
	if err := x.open(nil); err != nil {
		return nil, err
	}
	{{- end}}
	m := new({{.Reply}})
	if err := x.RecvMsg(m); err != nil {
		return nil, err
	}
	return m, nil
}
{{- end}}

{{- if and .ClientStreaming (not .ServerStreaming)}}
func (x *{{$svrType}}_{{.Name}}HTTPClient) CloseAndRecv() (*{{.Reply}}, error) {
	if err := x.open(nil); err != nil {
		return nil, err
	}
	m := new({{.Reply}})
	if err := x.ClientStream.CloseAndRecv({{if .ResponseBodyJSON}}http.FieldBody(m, {{printf "%q" .ResponseBodyField}}){{else if .ResponseBody}}&m{{.ResponseBody}}{{else}}m{{end}}); err != nil {
		return nil, err
	}
	return m, nil
}
{{- end}}
{{- end}}
{{end}}

{{range .MethodSets}}
	{{- if ne .Comment ""}}
	{{.Comment}}
	{{- end}}
{{- if .ClientStreaming}}
func (c *{{$svrType}}HTTPClientImpl) {{.Name}}(ctx context.Context, opts ...http.CallOption) ({{$svrType}}_{{.Name}}Client, error) {
	pattern := {{printf "%q" .PathTemplate}}
	opts = append([]http.CallOption{
		http.Accept("{{if .ResponseBodyJSON}}application/json{{else}}application/protojson{{end}}"),
		{{- if not .BodyHTTPBody}}
		http.ContentType("{{if .BodyJSON}}application/json{{else}}application/protojson{{end}}"),
		{{- end}}
		http.Operation(Operation{{$svrType}}{{.OriginalName}}),
		http.PathTemplate(pattern),
	}, opts...)
	return &{{$svrType}}_{{.Name}}HTTPClient{ctx: ctx, cc: c.cc, pattern: pattern, opts: opts}, nil
}
{{- else if .ServerStreaming}}
func (c *{{$svrType}}HTTPClientImpl) {{.Name}}(ctx context.Context, in *{{.Request}}, opts ...http.CallOption) ({{$svrType}}_{{.Name}}Client, error) {
	pattern := {{printf "%q" .PathTemplate}}
	{{- if .HasBody}}
		{{- if or (eq .BodyField "*") (eq .BodyField "")}}
	path := http.BuildPath(pattern, in)
		{{- else}}
	path := http.BuildPath(pattern, in, http.WithQueryParams(), http.WithOmitFields({{printf "%q" .BodyQueryName}}))
		{{- end}}
	opts = append([]http.CallOption{
		http.Accept("text/event-stream{{if .ResponseBodyJSON}}, application/json{{end}}"),
		{{- if .BodyHTTPBody}}
		http.ContentType(http.BodyContentType(in{{.Body}})),
		{{- else}}
		http.ContentType("{{if .BodyJSON}}application/json{{else}}application/protojson{{end}}"),
		{{- end}}
		http.Operation(Operation{{$svrType}}{{.OriginalName}}),
		http.PathTemplate(pattern),
	}, opts...)
	stream, err := c.cc.ServerSentEvent(ctx, {{printf "%q" .Method}}, path, {{if .BodyJSON}}http.FieldBody(in, {{printf "%q" .BodyField}}){{else}}in{{.Body}}{{end}}, opts...)
	{{- else}}
	path := http.BuildPath(pattern, in, http.WithQueryParams())
	opts = append([]http.CallOption{
		http.Accept("text/event-stream{{if .ResponseBodyJSON}}, application/json{{end}}"),
		http.ContentType("{{if .BodyJSON}}application/json{{else}}application/protojson{{end}}"),
		http.Operation(Operation{{$svrType}}{{.OriginalName}}),
		http.PathTemplate(pattern),
	}, opts...)
	stream, err := c.cc.ServerSentEvent(ctx, {{printf "%q" .Method}}, path, nil, opts...)
	{{- end}}
	if err != nil {
		return nil, err
	}
	return &{{$svrType}}_{{.Name}}HTTPClient{ClientStream: stream}, nil
}
{{- else}}
func (c *{{$svrType}}HTTPClientImpl) {{.Name}}(ctx context.Context, in *{{.Request}}, opts ...http.CallOption) (*{{.Reply}}, error) {
	var out {{.Reply}}
	pattern := {{printf "%q" .PathTemplate}}
	{{- if .HasBody}}
		{{- if or (eq .BodyField "*") (eq .BodyField "")}}
	path := http.BuildPath(pattern, in)
		{{- else}}
	path := http.BuildPath(pattern, in, http.WithQueryParams(), http.WithOmitFields({{printf "%q" .BodyQueryName}}))
		{{- end}}
	opts = append([]http.CallOption{
		http.Accept("{{if .ResponseBodyJSON}}application/json{{else}}application/protojson{{end}}"),
		{{- if .BodyHTTPBody}}
		http.ContentType(http.BodyContentType(in{{.Body}})),
		{{- else}}
		http.ContentType("{{if .BodyJSON}}application/json{{else}}application/protojson{{end}}"),
		{{- end}}
		http.Operation(Operation{{$svrType}}{{.OriginalName}}),
		http.PathTemplate(pattern),
	}, opts...)
	{{- else}}
	path := http.BuildPath(pattern, in, http.WithQueryParams())
	opts = append([]http.CallOption{
		http.Accept("{{if .ResponseBodyJSON}}application/json{{else}}application/protojson{{end}}"),
		http.Operation(Operation{{$svrType}}{{.OriginalName}}),
		http.PathTemplate(pattern),
	}, opts...)
	{{- end}}
	{{if .HasBody -}}
	err := c.cc.Invoke(ctx, {{printf "%q" .Method}}, path, {{if .BodyJSON}}http.FieldBody(in, {{printf "%q" .BodyField}}){{else}}in{{.Body}}{{end}}, {{if .ResponseBodyJSON}}http.FieldBody(&out, {{printf "%q" .ResponseBodyField}}){{else}}&out{{.ResponseBody}}{{end}}, opts...)
	{{else -}}
	err := c.cc.Invoke(ctx, {{printf "%q" .Method}}, path, nil, {{if .ResponseBodyJSON}}http.FieldBody(&out, {{printf "%q" .ResponseBodyField}}){{else}}&out{{.ResponseBody}}{{end}}, opts...)
	{{end -}}
	if err != nil {
		return nil, err
	}
	return &out, nil
}
{{- end}}
{{end}}

{{- define "bindPath" -}}
{{if .PathBindCode -}}
if http.UseDefaultPathDecoder(ctx) {
    {{.PathBindCode}}
} else {{end}}if err := ctx.BindVars(&in); err != nil {
    return err
}
{{- end}}
