package main

import (
	"bytes"
	"database/sql"
	"math"
	"path/filepath"
	"testing"
)

func putGridPoint(b []byte, p gridPoint) {
	for i, n := range p {
		le.PutUint32(b[i*4:], uint32(n))
	}
}

// appendFSDVector returns the new file contents and a payload-relative pointer.
func appendFSDVector(b, payload []byte, count uint64) ([]byte, uint64) {
	start := len(b) + 8
	b = append(b, make([]byte, 8)...)
	b = append(b, payload...)
	le.PutUint64(b[start-8:], count)
	le.PutUint64(b[24:], uint64(len(b)-32))
	return b, uint64(start - 32)
}

func TestConstructionParts(t *testing.T) {
	b := tableFixture(constructionPartsSchema, 64, 42, 43)
	var ptr uint64
	cells := make([]byte, 48)
	putGridPoint(cells[0:], gridPoint{-1, 0, 0})
	putGridPoint(cells[16:], gridPoint{0, 1, 0})
	putGridPoint(cells[32:], gridPoint{-1, 0, 1})
	for i := 0; i < len(cells); i += 16 {
		le.PutUint32(cells[i+12:], 1)
	}
	b, ptr = appendFSDVector(b, cells, 3)
	le.PutUint64(b[80:], ptr)
	cellStart := int(ptr) + 32
	b, ptr = appendFSDVector(b, []byte("z_negative"), uint64(len("z_negative")))
	exterior := make([]byte, 64)
	le.PutUint64(exterior, ptr)
	putGridPoint(exterior[44:], gridPoint{2, -3, 4})
	b, ptr = appendFSDVector(b, exterior, 1)
	le.PutUint64(b[80+24:], ptr)
	le.PutUint32(b[80+40:], math.Float32bits(-0.5))
	le.PutUint32(b[80+52:], 1|2|8)
	parts, err := readConstructionParts(b)
	if err != nil {
		t.Fatal(err)
	}
	p := parts[42]
	if p.origin == nil || *p.origin != [3]float64{-0.5, 0, 0} || len(p.masks) != 2 {
		t.Fatalf("unexpected part: %+v", p)
	}
	m := p.masks["cells"]
	if m.min != (gridPoint{-1, 0, 0}) || m.size != (gridPoint{2, 2, 2}) || m.count != 3 || !bytes.Equal(m.bits, []byte{0b00011001}) {
		t.Fatalf("unexpected mask: %+v", m)
	}
	m = p.masks["z_negative"]
	if m.min != (gridPoint{2, -3, 4}) || m.count != 1 || !bytes.Equal(m.bits, []byte{1}) {
		t.Fatalf("unexpected exterior mask: %+v", m)
	}
	if parts[43].origin != nil || len(parts[43].masks) != 0 {
		t.Fatal("absent geometry should stay absent")
	}
	b[cellStart+12] = 0
	if _, err := readConstructionParts(b); err == nil {
		t.Fatal("accepted a cell without z")
	}
	b[cellStart+12] = 1
	le.PutUint64(b[cellStart-8:], ^uint64(0))
	if _, err := readConstructionParts(b); err == nil {
		t.Fatal("accepted an oversized vector")
	}
}

func TestConstructionMaskLimits(t *testing.T) {
	for _, points := range [][]gridPoint{
		{{0, 0, 0}, {0, 0, 0}},
		{{math.MinInt32, 0, 0}, {math.MaxInt32, 0, 0}},
		{{0, 0, 0}, {1024, 1024, 1024}},
	} {
		if _, err := packConstructionMask(points); err == nil {
			t.Fatalf("accepted invalid points %v", points)
		}
	}
}

func TestConstructionModulesAndDatabase(t *testing.T) {
	b := tableFixture(constructionModulesSchema, 176, 99)
	b, ptr := appendFSDVector(b, []byte("interior"), uint64(len("interior")))
	le.PutUint64(b[80+128:], ptr)
	putGridPoint(b[80+148:], gridPoint{1, 4, 2})
	modules, err := readConstructionModules(b)
	if err != nil || modules[99] != (constructionModule{1, 4, 2, "interior"}) {
		t.Fatalf("modules: %v, %v", modules, err)
	}
	b[23] ^= 1
	if _, err := readConstructionModules(b); err == nil {
		t.Fatal("accepted unknown construction schema")
	}
	b[23] ^= 1
	putGridPoint(b[80+148:], gridPoint{-1, 4, 2})
	if _, err := readConstructionModules(b); err == nil {
		t.Fatal("accepted negative module height")
	}

	mask, err := packConstructionMask([]gridPoint{{-2, 0, 0}, {1, 0, 0}})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := packConstructionMask(nil)
	if err != nil {
		t.Fatal(err)
	}
	geometry := &constructionGeometry{map[uint32]constructionPart{
		42: {masks: map[string]constructionMask{"cells": mask}},
		43: {masks: map[string]constructionMask{"cells": empty}},
	}, modules}
	path := filepath.Join(t.TempDir(), "static_data.db")
	if err := writeDatabase(path, nil, nil, nil, nil, geometry); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("version: %d, %v", version, err)
	}
	var x, size, count int
	var bits []byte
	if err := db.QueryRow(`SELECT minX,sizeX,cellCount,bits FROM ConstructionGridMasks WHERE typeId=42 AND kind='cells'`).Scan(&x, &size, &count, &bits); err != nil || x != -2 || size != 4 || count != 2 || !bytes.Equal(bits, []byte{9}) {
		t.Fatalf("stored mask: %d, %d, %d, %v, %v", x, size, count, bits, err)
	}
	var module constructionModule
	if err := db.QueryRow(`SELECT height,length,width,placement FROM ConstructionModules WHERE typeId=99`).Scan(&module.height, &module.length, &module.width, &module.placement); err != nil || module != modules[99] {
		t.Fatalf("stored module: %+v, %v", module, err)
	}
}
