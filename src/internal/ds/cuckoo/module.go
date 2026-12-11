// Registration of the cuckoo filter as a module data type.

package cuckoo

import (
	"io"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the cuckoo filter's module data type: TYPE reports "MBbloomCF",
// the name RedisBloom registers. There is no count command: CF.COUNT counts
// one item, not the filter.
var Type = &storage.ModuleType{
	NoCopy:      true,
	Tag:         storage.TagCuckoo,
	Name:        "MBbloomCF",
	Display:     "Cuckoo filter",
	InfoCommand: "CF.INFO",
	Decode:      decodeValue,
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
