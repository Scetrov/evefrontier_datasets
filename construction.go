package main

import (
	"database/sql"
	"fmt"
	"maps"
	"math"
	"slices"
)

// Exact Stillness Cycle 8 (build 3876833) construction layouts.
const (
	constructionPartsSchema   = "79eb72d6c7bdf3ba7737465d8e88d55b3cc950941ba7b969"
	constructionModulesSchema = "b6dbc06ca8a94a058848635532349a0f3f6f824651fff9ec"
	constructionPartsURI      = "res:/staticdata/creation_parts.fsdbinary"
	constructionModulesURI    = "res:/staticdata/creation_modules.fsdbinary"
	maxGridCells              = 1 << 20
	maxConstructionCells      = 1 << 20 // Bound total work across all vectors in a resource.
)

var exteriorFacings = []string{"x_negative", "x_positive", "y_negative", "y_positive", "z_negative", "z_positive"}

type gridPoint [3]int32

type constructionMask struct {
	min, size gridPoint
	count     int
	bits      []byte
}

type constructionPart struct {
	origin *[3]float64
	masks  map[string]constructionMask
}

type constructionModule struct {
	height, length, width int32
	placement             string
}

type constructionGeometry struct {
	parts   map[uint32]constructionPart
	modules map[uint32]constructionModule
}

func constructionVector(b []byte, ptr uint64, stride int, remaining *int) ([]byte, error) {
	if ptr < 8 || ptr > uint64(len(b)-32) {
		return nil, fmt.Errorf("invalid vector pointer")
	}
	start := int(ptr) + 32
	n := le.Uint64(b[start-8:])
	if n > uint64(*remaining) || n > uint64((len(b)-start)/stride) {
		return nil, fmt.Errorf("invalid vector count %d", n)
	}
	*remaining -= int(n)
	return b[start : start+int(n)*stride], nil
}

func readGridPoint(b []byte) gridPoint {
	return gridPoint{int32(le.Uint32(b)), int32(le.Uint32(b[4:])), int32(le.Uint32(b[8:]))}
}

func packConstructionMask(points []gridPoint) (constructionMask, error) {
	mask := constructionMask{count: len(points), bits: []byte{}}
	if len(points) == 0 {
		return mask, nil
	}
	lo, hi := points[0], points[0]
	for _, point := range points {
		for axis, coord := range point {
			lo[axis], hi[axis] = min(lo[axis], coord), max(hi[axis], coord)
		}
	}
	mask.min = lo
	volume := int64(1)
	for axis := range lo {
		width := int64(hi[axis]) - int64(lo[axis]) + 1
		if width > maxGridCells/volume {
			return constructionMask{}, fmt.Errorf("grid volume exceeds %d cells", maxGridCells)
		}
		mask.size[axis] = int32(width)
		volume *= width
	}
	mask.bits = make([]byte, (volume+7)/8)
	for _, point := range points {
		x, y, z := point[0]-lo[0], point[1]-lo[1], point[2]-lo[2]
		i := x + mask.size[0]*(y+mask.size[1]*z)
		bit := byte(1 << (i % 8))
		if mask.bits[i/8]&bit != 0 {
			return constructionMask{}, fmt.Errorf("duplicate grid cell %v", point)
		}
		mask.bits[i/8] |= bit
	}
	return mask, nil
}

func readConstructionParts(b []byte) (map[uint32]constructionPart, error) {
	entries, err := fsdEntries(b, constructionPartsSchema, 64)
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]constructionPart, len(entries))
	remaining := maxConstructionCells
	maskBudget := 64 << 20 // Bound cumulative allocations, including sparse bounding boxes.
	for id, v := range entries {
		part := constructionPart{masks: make(map[string]constructionMask)}
		flags := le.Uint32(v[52:])
		if flags&1 != 0 {
			origin := [3]float64{}
			for i := range origin {
				origin[i] = float64(math.Float32frombits(le.Uint32(v[40+4*i:])))
				if math.IsInf(origin[i], 0) || math.IsNaN(origin[i]) {
					return nil, fmt.Errorf("part %d: non-finite cell origin", id)
				}
			}
			part.origin = &origin
		}
		groups := make(map[string][]gridPoint)
		if flags&2 != 0 {
			cells, err := constructionVector(b, le.Uint64(v), 16, &remaining)
			if err != nil {
				return nil, fmt.Errorf("part %d cells: %w", id, err)
			}
			points := make([]gridPoint, 0, len(cells)/16)
			for i := 0; i < len(cells); i += 16 {
				if le.Uint32(cells[i+12:])&1 == 0 {
					return nil, fmt.Errorf("part %d: cell missing z coordinate", id)
				}
				points = append(points, readGridPoint(cells[i:]))
			}
			groups["cells"] = points
		}
		if flags&8 != 0 {
			cells, err := constructionVector(b, le.Uint64(v[24:]), 64, &remaining)
			if err != nil {
				return nil, fmt.Errorf("part %d exterior cells: %w", id, err)
			}
			facings := make(map[uint64]string)
			for i := 0; i < len(cells); i += 64 {
				ptr := le.Uint64(cells[i:])
				facing, ok := facings[ptr]
				if !ok {
					facing, err = fsdString(b, ptr)
					if err != nil || !slices.Contains(exteriorFacings, facing) {
						return nil, fmt.Errorf("part %d: invalid exterior facing", id)
					}
					facings[ptr] = facing
				}
				groups[facing] = append(groups[facing], readGridPoint(cells[i+44:]))
			}
		}
		for kind, points := range groups {
			mask, err := packConstructionMask(points)
			if err != nil {
				return nil, fmt.Errorf("part %d %s: %w", id, kind, err)
			}
			maskBudget -= len(mask.bits)
			if maskBudget < 0 {
				return nil, fmt.Errorf("construction masks exceed storage limit")
			}
			part.masks[kind] = mask
		}
		out[id] = part
	}
	return out, nil
}

func readConstructionModules(b []byte) (map[uint32]constructionModule, error) {
	entries, err := fsdEntries(b, constructionModulesSchema, 176)
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]constructionModule, len(entries))
	for id, v := range entries {
		d := readGridPoint(v[148:])
		if d[0] <= 0 || d[1] <= 0 || d[2] <= 0 || int64(d[0])*int64(d[1]) > maxGridCells/int64(d[2]) {
			return nil, fmt.Errorf("module %d: invalid occupancy dimensions %v", id, d)
		}
		placement, err := fsdString(b, le.Uint64(v[128:]))
		if err != nil || (placement != "interior" && placement != "exterior") {
			return nil, fmt.Errorf("module %d: invalid placement", id)
		}
		out[id] = constructionModule{d[0], d[1], d[2], placement}
	}
	return out, nil
}

func loadConstructionGeometry(g *game) (*constructionGeometry, error) {
	b, err := g.get(constructionPartsURI)
	if err != nil {
		return nil, fmt.Errorf("load construction parts: %w", err)
	}
	parts, err := readConstructionParts(b)
	if err != nil {
		return nil, fmt.Errorf("decode construction parts: %w", err)
	}
	b, err = g.get(constructionModulesURI)
	if err != nil {
		return nil, fmt.Errorf("load construction modules: %w", err)
	}
	modules, err := readConstructionModules(b)
	if err != nil {
		return nil, fmt.Errorf("decode construction modules: %w", err)
	}
	return &constructionGeometry{parts, modules}, nil
}

func writeConstructionGeometry(tx *sql.Tx, geometry *constructionGeometry) error {
	if _, err := tx.Exec(`
PRAGMA user_version = 2;
CREATE TABLE ConstructionParts (
 typeId INTEGER PRIMARY KEY, cellOriginX REAL, cellOriginY REAL, cellOriginZ REAL
);
CREATE TABLE ConstructionGridMasks (
 typeId INTEGER NOT NULL REFERENCES ConstructionParts(typeId), kind TEXT NOT NULL,
 minX INTEGER NOT NULL, minY INTEGER NOT NULL, minZ INTEGER NOT NULL,
 sizeX INTEGER NOT NULL, sizeY INTEGER NOT NULL, sizeZ INTEGER NOT NULL,
 cellCount INTEGER NOT NULL, bits BLOB NOT NULL, PRIMARY KEY (typeId, kind)
) WITHOUT ROWID;
CREATE TABLE ConstructionModules (
 typeId INTEGER PRIMARY KEY, height INTEGER NOT NULL, length INTEGER NOT NULL,
 width INTEGER NOT NULL, placement TEXT NOT NULL
);`); err != nil {
		return err
	}
	partIDs := make([]uint32, 0, len(geometry.parts))
	for id := range geometry.parts {
		partIDs = append(partIDs, id)
	}
	slices.Sort(partIDs)
	for _, id := range partIDs {
		part := geometry.parts[id]
		var origin [3]any
		if part.origin != nil {
			for i, value := range part.origin {
				origin[i] = value
			}
		}
		if _, err := tx.Exec("INSERT INTO ConstructionParts VALUES (?, ?, ?, ?)", id, origin[0], origin[1], origin[2]); err != nil {
			return err
		}
		for _, kind := range slices.Sorted(maps.Keys(part.masks)) {
			mask := part.masks[kind]
			if _, err := tx.Exec("INSERT INTO ConstructionGridMasks VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				id, kind, mask.min[0], mask.min[1], mask.min[2], mask.size[0], mask.size[1], mask.size[2], mask.count, mask.bits); err != nil {
				return err
			}
		}
	}
	moduleIDs := make([]uint32, 0, len(geometry.modules))
	for id := range geometry.modules {
		moduleIDs = append(moduleIDs, id)
	}
	slices.Sort(moduleIDs)
	for _, id := range moduleIDs {
		m := geometry.modules[id]
		if _, err := tx.Exec("INSERT INTO ConstructionModules VALUES (?, ?, ?, ?, ?)", id, m.height, m.length, m.width, m.placement); err != nil {
			return err
		}
	}
	return nil
}
