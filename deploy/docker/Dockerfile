FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/study-flow/ ./cmd/study-flow/
RUN CGO_ENABLED=1 go build -o /out/study-flow ./cmd/study-flow

FROM ubuntu:24.04

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home --home-dir /home/studyflow studyflow \
    && mkdir -p /data/config \
    && chown -R studyflow:studyflow /data /home/studyflow

WORKDIR /app
COPY --from=build --chown=studyflow:studyflow /out/study-flow /app/study-flow

ENV TZ=Europe/Moscow

USER studyflow
VOLUME ["/data"]
EXPOSE 8080

CMD ["/app/study-flow", "-host", "0.0.0.0", "-port", "8080", "-db", "/data/my-plan.db"]
