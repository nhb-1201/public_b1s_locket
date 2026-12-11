package handler

import (
	_ "embed"
	"encoding/json"
	"sync"
)

//go:embed photobooth_manifest.json
var photoboothManifestJSON []byte

// PhotoboothRect la vung anh trong khung photobooth (he toa do 1200x1200).
type PhotoboothRect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// PhotoboothFrame la 1 khung photobooth B1sPotoBot_* trong catalog.
type PhotoboothFrame struct {
	ID         string           `json:"id"`
	Name       string           `json:"name"`
	Group      string           `json:"group"`
	File       string           `json:"file"`
	Premium    bool             `json:"premium"`
	Tags       []string         `json:"tags"`
	Width      int              `json:"width"`
	Height     int              `json:"height"`
	WorkerPath string           `json:"worker_path"`
	URL        string           `json:"url"`
	Thumb      string           `json:"thumb"`
	Raw        string           `json:"raw"`
	Slots      int              `json:"slots"`
	Geo        []PhotoboothRect `json:"geo"`
}

// PhotoboothCatalog la noi dung photobooth_manifest.json.
type PhotoboothCatalog struct {
	Version string            `json:"version"`
	Updated string            `json:"updated"`
	Brand   string            `json:"brand"`
	Frames  []PhotoboothFrame `json:"frames"`
}

var (
	photoboothManifestOnce  sync.Once
	photoboothManifestCache *PhotoboothCatalog
	photoboothManifestErr   error
)

// PhotoboothManifestJSON tra ve noi dung file photobooth_manifest.json (embed).
func PhotoboothManifestJSON() []byte {
	return photoboothManifestJSON
}

// PhotoboothManifest tra ve catalog photobooth da parse (cache trong RAM).
func PhotoboothManifest() (*PhotoboothCatalog, error) {
	photoboothManifestOnce.Do(func() {
		catalog := &PhotoboothCatalog{}
		if err := json.Unmarshal(photoboothManifestJSON, catalog); err != nil {
			photoboothManifestCache = &PhotoboothCatalog{}
			photoboothManifestErr = err
			return
		}
		photoboothManifestCache = catalog
	})
	return photoboothManifestCache, photoboothManifestErr
}

// PhotoboothCount — so khung photobooth da parse (diagnostics/tests).
func PhotoboothCount() int {
	catalog, err := PhotoboothManifest()
	if err != nil || catalog == nil {
		return 0
	}
	return len(catalog.Frames)
}
