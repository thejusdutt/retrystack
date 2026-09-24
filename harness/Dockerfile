FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir /out && for d in cmd/counter cmd/fetch $(ls -d scenarios/*/client scenarios/*/mid 2>/dev/null); do \
      CGO_ENABLED=0 go build -o /out/$(echo $d | tr / _) ./$d || exit 1; done

FROM alpine:3.20
COPY --from=build /out /out
