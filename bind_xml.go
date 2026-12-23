package credo

import (
	"encoding"
	"encoding/xml"
	"fmt"
	"net/http"
	"reflect"
	"sync"
)

var (
	xmlUnmarshalerType  = reflect.TypeFor[xml.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// xmlTargetInfo is what an XML bind into a type depends on.
type xmlTargetInfo struct {
	// declared reports that the type takes part in XML.
	declared bool
	// exposed is the path of the first field that JSON leaves out and XML
	// would set, or empty.
	exposed string
}

// xmlTargets caches the answer for each target type (reflect.Type to
// xmlTargetInfo).
var xmlTargets sync.Map

// checkXMLTarget refuses a target type that does not take part in XML with a
// 415, and one that exposes a field JSON leaves out as a developer error.
func checkXMLTarget(t reflect.Type, mediaType string) error {
	cached, ok := xmlTargets.Load(t)
	if !ok {
		root := t
		for !decodesItself(root, xmlUnmarshalerType) && isXMLContainer(root) {
			root = root.Elem()
		}
		info := xmlTargetInfo{declared: declaresXML(root, map[reflect.Type]bool{})}
		if info.declared {
			info.exposed = exposedToXML(root, "", map[reflect.Type]bool{})
		}
		cached, _ = xmlTargets.LoadOrStore(t, info)
	}
	info := cached.(xmlTargetInfo)
	if !info.declared {
		return NewHTTPError(http.StatusUnsupportedMediaType).
			WithDetails(map[string]any{"content_type": mediaType}).
			WithInternal(fmt.Errorf("credo: bind: %s declares no XML names, so an XML body does not bind into it; "+
				"to accept one, add an XMLName field or name its fields with xml tags", t))
	}
	if info.exposed != "" {
		return invalidBindTarget(fmt.Sprintf(`credo: bind: field %s of %s is tagged json:"-", which encoding/xml does not read, `+
			`so an XML body would set it; tag it xml:"-", or give it an XML name`, info.exposed, t))
	}
	return nil
}

// decodesItself reports whether encoding/xml hands a value of type t to a
// method of its own, declared by iface.
func decodesItself(t, iface reflect.Type) bool {
	return t.Implements(iface) || reflect.PointerTo(t).Implements(iface)
}

// isXMLContainer reports whether encoding/xml decodes an element into what t
// holds: it allocates a pointer and appends to a slice.
func isXMLContainer(t reflect.Type) bool {
	return t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice
}

// declaresXML reports whether t decodes XML itself or, as a struct, names
// itself or a field of its own or of an embedded struct. An xml:"-" alone
// names nothing.
func declaresXML(t reflect.Type, path map[reflect.Type]bool) bool {
	if decodesItself(t, xmlUnmarshalerType) {
		return true
	}
	if t.Kind() != reflect.Struct || path[t] {
		return false
	}
	path[t] = true
	for f := range t.Fields() {
		if tag := f.Tag.Get("xml"); tag == "-" {
			continue
		} else if tag != "" && f.IsExported() || f.Name == "XMLName" {
			return true
		}
		if st, ok := embeddedStruct(f); ok && declaresXML(st, path) {
			return true
		}
	}
	return false
}

// exposedToXML returns the path of the first field under t that is tagged
// json:"-", has no xml tag and is set by encoding/xml, or "". It walks what the
// decoder walks and stops at a type that decodes itself.
func exposedToXML(t reflect.Type, prefix string, path map[reflect.Type]bool) string {
	for isXMLContainer(t) && !decodesItself(t, xmlUnmarshalerType) {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || path[t] ||
		decodesItself(t, xmlUnmarshalerType) || decodesItself(t, textUnmarshalerType) {
		return ""
	}
	path[t] = true
	for f := range t.Fields() {
		tag, tagged := f.Tag.Lookup("xml")
		_, embedded := embeddedStruct(f)
		if tag == "-" || !f.IsExported() && !embedded || f.Name == "XMLName" {
			continue
		}
		name := prefix + f.Name
		if !tagged && f.Tag.Get("json") == "-" {
			return name
		}
		if found := exposedToXML(f.Type, name+".", path); found != "" {
			return found
		}
	}
	return ""
}
