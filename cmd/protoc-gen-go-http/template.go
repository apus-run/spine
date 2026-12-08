package main

import (
	"bytes"
	_ "embed"
	"strings"
	"text/template"
)

//go:embed httpTemplate.tpl
var httpTemplate string

type serviceDesc struct {
	ServiceType string // Greeter
	ServiceName string // helloworld.Greeter
	Metadata    string // api/helloworld/helloworld.proto
	Methods     []*methodDesc
	MethodSets  map[string]*methodDesc
}

type methodDesc struct {
	// method
	Name         string
	OriginalName string
	Num          int
	Request      string
	Reply        string
	Comment      string
	// http_rule
	Path                 string // compiled ServeMux pattern path
	PathTemplate         string // original google.api.http path template
	Method               string
	RegisterMethod       string // method used for server registration (GET for WebSocket)
	Action               string // custom-verb suffix ("" when absent)
	Vars                 []compiledVar
	PathBindCode         string // optional Open API path field assignments
	HasVars              bool
	HasBody              bool
	Body                 string
	BodyField            string
	BodyQueryName        string
	BodyHTTPBody         bool
	BodyMessage          bool
	BodyJSON             bool
	ResponseBody         string
	ResponseBodyField    string
	ResponseBodyHTTPBody bool
	ResponseBodyJSON     bool
	ReplyHTTPBody        bool
	ClientStreaming      bool
	StreamNeedsRequest   bool
	ServerStreaming      bool
}

func (s *serviceDesc) execute() string {
	s.MethodSets = make(map[string]*methodDesc)
	for _, m := range s.Methods {
		s.MethodSets[m.Name] = m
	}
	buf := new(bytes.Buffer)
	tmpl, err := template.New("http").Parse(strings.TrimSpace(httpTemplate))
	if err != nil {
		panic(err)
	}
	if err := tmpl.Execute(buf, s); err != nil {
		panic(err)
	}
	return strings.Trim(buf.String(), "\r\n")
}
