# 多阶段静态构建：纯 Go 标准库，零外部依赖，无 CGO。
ARG GO_IMAGE=golang:1.24-alpine
ARG ALPINE_IMAGE=alpine:3.21

FROM ${GO_IMAGE} AS build
ARG VERSION=docker
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/sc-max-api . \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/sc-max-api-probe ./cmd/probe

FROM ${ALPINE_IMAGE}
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -H -u 10001 app \
 && mkdir -p /app/data \
 && chown -R 10001:10001 /app
USER 10001:10001
WORKDIR /app
COPY --from=build /out/sc-max-api /app/sc-max-api
COPY --from=build /out/sc-max-api-probe /app/sc-max-api-probe
ENV TZ=Asia/Shanghai \
    SCNET2API_HOST=0.0.0.0 \
    SCNET2API_PORT=10088 \
    SCNET2API_DATA_PATH=/app/data/data.json
VOLUME ["/app/data"]
EXPOSE 10088
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/sc-max-api", "-healthcheck"]
ENTRYPOINT ["/app/sc-max-api"]
