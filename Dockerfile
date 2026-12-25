FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/articles ./examples/articles
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/articles /articles
EXPOSE 8000
ENV CICADEL_ADDRESS=0.0.0.0:8000
ENTRYPOINT ["/articles"]
CMD ["runserver"]
