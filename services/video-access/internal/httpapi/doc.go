// Package httpapi — HTTP API video-access по контракту api/video-access.v1.yaml
// (сервер — oapi-codegen strict-server в gen/): служебные /healthz, /readyz,
// /metrics и API панели /v1/* (Bearer VIDEO_ACCESS_TOKEN_<CALLER>). Ответы — только
// ID сделок, коды и статусы, без ПДн.
package httpapi
