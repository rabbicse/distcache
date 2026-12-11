package bloom

import (
	"io"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the Bloom filter's module data type: TYPE reports "MBbloom--",
// the name RedisBloom registers.
var Type = &storage.ModuleType{
	Tag:          storage.TagBloom,
	Name:         "MBbloom--",
	Display:      "Bloom filter",
	InfoCommand:  "BF.INFO",
	CountCommand: "BF.CARD",
	NoCopy:       true,
	Decode:       decodeValue,
}

// decodeValue adapts DecodeFrom to storage.ModuleType.Decode without turning
// a nil *Filter into a non-nil interface.
func decodeValue(r io.Reader, n int64) (storage.ModuleValue, error) {
	f, err := DecodeFrom(r, n)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func init() { storage.RegisterModuleType(Type) }

// ModuleType implements storage.ModuleValue.
func (f *Filter) ModuleType() *storage.ModuleType { return Type }

// CloneModule implements storage.ModuleValue.
func (f *Filter) CloneModule() storage.ModuleValue { return f.Clone() }
