package http

import (
	"net/http"
	"net/url"

	"google.golang.org/protobuf/proto"

	"github.com/apus-run/spine/v3/encoding/form"
	"github.com/apus-run/spine/v3/errors"
)

func bindQuery(vars url.Values, target any) error {
	if _, ok := target.(proto.Message); ok && len(vars) == 0 && form.IsDefaultCodec() {
		return nil
	}
	if err := form.Decode(vars, target); err != nil {
		return errors.BadRequest("CODEC", err.Error())
	}
	return nil
}

func bindForm(req *http.Request, target any) error {
	if err := req.ParseForm(); err != nil {
		return err
	}
	if err := form.Decode(req.Form, target); err != nil {
		return errors.BadRequest("CODEC", err.Error())
	}
	return nil
}
