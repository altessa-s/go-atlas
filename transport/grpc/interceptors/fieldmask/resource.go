// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package fieldmask

import (
	"strings"

	"github.com/altessa-s/proto-gen-go/io/altessa/badrequest/v1"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/structpb"

	pbfieldmask "github.com/altessa-s/go-aip/fieldmask"
)

const (
	readMaskFieldName      = "read_mask"
	invalidReadMaskMessage = "Invalid read field mask"
	invalidReadMaskPath    = "invalid field mask path"
)

// readResource resolves, once per method, the resource a resource-relative
// read mask of method addresses: the element of the output's single repeated
// message field for a collection method, else the output itself. It is nil
// when the method is not in the global registry.
func (i *interceptor) readResource(method string) protoreflect.MessageDescriptor {
	if cached, ok := i.resources.Load(method); ok {
		md, _ := cached.(protoreflect.MessageDescriptor)
		return md
	}
	resource := methodOutput(method)
	if resource == nil {
		// Cache registered methods only, so a miss can be resolved after registration.
		return nil
	}
	if items := itemsField(resource); items != nil && collectionMethod(method) {
		resource = items.Message()
	}
	cached, _ := i.resources.LoadOrStore(method, resource)
	md, _ := cached.(protoreflect.MessageDescriptor)
	return md
}

// collectionMethod reports a List, Search or BatchGet method by its short name.
func collectionMethod(method string) bool {
	short := shortMethod(method)
	return strings.HasPrefix(short, "List") || strings.HasPrefix(short, "Search") || strings.HasPrefix(short, "BatchGet")
}

// methodOutput returns the output message of a "/package.Service/Method" name
// from the global registry, or nil when it is not registered.
func methodOutput(method string) protoreflect.MessageDescriptor {
	service, name, ok := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	if !ok {
		return nil
	}
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return nil
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil
	}
	md := sd.Methods().ByName(protoreflect.Name(name))
	if md == nil {
		return nil
	}
	return md.Output()
}

// itemsField returns the single repeated message field of a collection
// response, or nil when it has none or several.
func itemsField(md protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	var items protoreflect.FieldDescriptor
	fields := md.Fields()
	for idx := range fields.Len() {
		f := fields.Get(idx)
		if !f.IsList() || f.Message() == nil {
			continue
		}
		if items != nil {
			return nil
		}
		items = f
	}
	return items
}

// validateResourcePaths checks each original path, including paths covered by
// a parent path in the parsed mask. A missing descriptor defers validation.
func validateResourcePaths(resource protoreflect.MessageDescriptor, paths []string) error {
	if resource == nil {
		return nil
	}
	for _, p := range paths {
		if p != "*" && pbfieldmask.ResolvePath(resource, p) == "" {
			return &pbfieldmask.ValidationError{Path: p, Reason: "path does not resolve against the resource descriptor"}
		}
	}
	return nil
}

// filterResources applies msk to every resource of a collection response and
// leaves its other fields untouched. Any other response is filtered whole.
func (ri *requestInterceptor) filterResources(resp proto.Message, msk pbfieldmask.FieldMask, paths []string) error {
	m := resp.ProtoReflect()
	items := itemsField(m.Descriptor())
	if items == nil || !collectionMethod(ri.meta.FullyMethodName) {
		return msk.Filter(resp)
	}
	if err := validateResourcePaths(items.Message(), paths); err != nil {
		return err
	}
	if all, err := msk.SelectsAll(); err != nil || all || len(msk) == 0 || !m.Has(items) {
		return err
	}
	if items.Message().FullName() == "google.protobuf.Value" {
		return filterDynamicResources(m, items, msk)
	}
	list := m.Get(items).List()
	for idx := range list.Len() {
		if err := msk.Filter(list.Get(idx).Message().Interface()); err != nil {
			return err
		}
	}
	return nil
}

// filterDynamicResources uses the collection walker to drop values that the
// mask cannot address. The scratch response holds only the resource list.
func filterDynamicResources(m protoreflect.Message, items protoreflect.FieldDescriptor, msk pbfieldmask.FieldMask) error {
	selection := pbfieldmask.FieldMask{"*": msk}
	if m.Descriptor().FullName() == "google.protobuf.ListValue" {
		// A leading wildcard is reserved for selecting everything. Give the
		// ListValue a parent so its element wildcard is below a named path.
		const key = "items"
		parent := dynamicpb.NewMessage((&structpb.Struct{}).ProtoReflect().Descriptor())
		fields := parent.Mutable(parent.Descriptor().Fields().ByName("fields")).Map()
		value := fields.NewValue().Message()
		value.Set(value.Descriptor().Fields().ByName("list_value"), protoreflect.ValueOfMessage(m))
		fields.Set(protoreflect.ValueOfString(key).MapKey(), protoreflect.ValueOfMessage(value))
		return filterResourceList(parent, pbfieldmask.FieldMask{key: selection})
	}
	scratch := m.New()
	scratch.Set(items, m.Get(items))
	if err := filterResourceList(scratch.Interface(), pbfieldmask.FieldMask{string(items.Name()): selection}); err != nil {
		return err
	}
	if scratch.Has(items) {
		m.Set(items, scratch.Get(items))
	} else {
		m.Clear(items)
	}
	return nil
}

func filterResourceList(msg proto.Message, selection pbfieldmask.FieldMask) error {
	// The resource-relative paths have already passed their length and depth
	// checks. The collection prefix is internal to the filter.
	return selection.Filter(msg, pbfieldmask.WithMaxPathLength(0), pbfieldmask.WithMaxPathDepth(0))
}

// resourceMaskError is the refusal of an invalid resource-relative read
// mask: the default refusal with a violation on the read mask field.
func (ri *requestInterceptor) resourceMaskError() error {
	field := readMaskFieldName
	if ri.opts.maskFieldName != "" {
		field = ri.opts.maskFieldName
	}
	st, err := status.New(codes.InvalidArgument, invalidReadMaskMessage).WithDetails(
		&errdetails.ErrorInfo{Reason: invalidFieldMaskReason},
		&badrequestv1.BadRequest{FieldViolations: []*badrequestv1.FieldViolation{{FieldPath: new(field), Message: new(invalidReadMaskPath)}}},
	)
	if err != nil {
		return invalidReadMaskStatus.Err()
	}
	return st.Err()
}
