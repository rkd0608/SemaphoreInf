package main

import (
	"bytes"
	"slices"
	"testing"
)

// A BuildKit plain log as `docker buildx build --progress=plain` prints it.
const buildKitSample = `#0 building with "desktop-linux" instance using docker driver

#1 [internal] load build definition from Dockerfile
#1 transferring dockerfile: 210B done
#1 DONE 0.0s

#2 [internal] load metadata for docker.io/library/python:3.12-slim
#2 DONE 0.6s

#4 [1/4] FROM docker.io/library/python:3.12-slim@sha256:abc
#4 CACHED

#5 [2/4] WORKDIR /app
#5 CACHED

#6 [3/4] COPY requirements.txt .
#6 DONE 0.1s

#7 [4/4] RUN pip install -r requirements.txt
#7 0.812 Collecting websockets
#7 DONE 4.2s

#8 exporting to image
#8 DONE 0.3s
`

func TestBuildKitLogCountsStepsAndCache(t *testing.T) {
	var forwarded bytes.Buffer
	var started []string
	log := newBuildKitLog(&forwarded, func(step string) { started = append(started, step) })
	// Written in uneven pieces, as a pipe delivers it.
	for i := 0; i < len(buildKitSample); i += 37 {
		if _, err := log.Write([]byte(buildKitSample[i:min(i+37, len(buildKitSample))])); err != nil {
			t.Fatal(err)
		}
	}
	if forwarded.String() != buildKitSample {
		t.Fatal("log was not forwarded unchanged")
	}
	if steps, cached := log.stats(); steps != 4 || cached != 2 {
		t.Fatalf("steps %d cached %d, want 4 and 2", steps, cached)
	}
	want := []string{"[1/4] FROM docker.io/library/python:3.12-slim@sha256:abc", "[2/4] WORKDIR /app", "[3/4] COPY requirements.txt .", "[4/4] RUN pip install -r requirements.txt"}
	if !slices.Equal(started, want) {
		t.Fatalf("steps started %q", started)
	}
	if tail := log.lastLines(); len(tail) != buildLogTail || tail[len(tail)-1] != "#8 DONE 0.3s" {
		t.Fatalf("tail %q", tail)
	}
}

func TestBuildKitLogMultiStage(t *testing.T) {
	log := newBuildKitLog(nil, nil)
	_, _ = log.Write([]byte("#3 [build 1/2] FROM golang\n#3 CACHED\n#9 [stage-1 2/2] COPY --from=build /out /\n#9 DONE 0.2s\n"))
	if steps, cached := log.stats(); steps != 2 || cached != 1 {
		t.Fatalf("steps %d cached %d", steps, cached)
	}
}
