// Copyright 2021-2026 ALTESSA SOLUTIONS INC. All rights reserved.
// Use of this source code is governed by license that can be found in
// the LICENSE file.

package mongo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/altessa-s/go-aip/pagination/pagetoken"

	"github.com/altessa-s/go-atlas/transport/grpc/interceptors/errstatus"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const validObjectID = "507f1f77bcf86cd799439011"

func TestNewCursor(t *testing.T) {
	t.Parallel()

	t.Run("valid ObjectID", func(t *testing.T) {
		t.Parallel()
		cursor, err := NewCursor(validObjectID)
		require.NoError(t, err)
		require.Equal(t, validObjectID, cursor.CursorId)
		require.Empty(t, cursor.Sort)
		require.Empty(t, cursor.Checksum)
	})

	t.Run("uppercase hex is valid", func(t *testing.T) {
		t.Parallel()
		cursor, err := NewCursor("507F1F77BCF86CD799439011")
		require.NoError(t, err)
		require.Equal(t, "507F1F77BCF86CD799439011", cursor.CursorId)
	})

	invalid := []struct {
		name     string
		cursorId string
	}{
		{"empty", ""},
		{"too short", "507f1f77bcf86cd79943901"},
		{"too long", "507f1f77bcf86cd7994390111"},
		{"non-hex character", "507f1f77bcf86cd79943901z"},
		{"ulid not accepted", "01ARZ3NDEKTSV4RRFFQ69G5FAV"},
	}

	for _, tt := range invalid {
		t.Run("invalid "+tt.name, func(t *testing.T) {
			t.Parallel()
			cursor, err := NewCursor(tt.cursorId)
			require.Error(t, err)
			require.Nil(t, cursor)
		})
	}
}

func TestMustNewCursor(t *testing.T) {
	t.Parallel()

	t.Run("valid ObjectID returns cursor", func(t *testing.T) {
		t.Parallel()
		cursor := MustNewCursor(validObjectID)
		require.Equal(t, validObjectID, cursor.CursorId)
	})

	t.Run("invalid ObjectID panics", func(t *testing.T) {
		t.Parallel()
		require.Panics(t, func() {
			MustNewCursor("not-an-object-id")
		})
	})
}

func TestCursorStringParseCursorRoundTrip(t *testing.T) {
	t.Parallel()

	t.Run("minimal cursor", func(t *testing.T) {
		t.Parallel()
		original := MustNewCursor(validObjectID)

		encoded := original.String()
		require.NotEmpty(t, encoded)

		decoded, err := ParseCursor(encoded)
		require.NoError(t, err)
		require.Equal(t, original, decoded)
	})

	t.Run("cursor with full metadata", func(t *testing.T) {
		t.Parallel()
		original, err := NewCursorWithMetadata(
			validObjectID,
			bson.D{{Key: "name", Value: 1}},
			"_id",
			bson.M{"status": "active"},
			"last-name-value",
		)
		require.NoError(t, err)
		require.NotEmpty(t, original.Sort, "non-default sort must be stored")
		require.NotEmpty(t, original.Checksum)
		require.NotEmpty(t, original.FilterHash)
		require.NotEmpty(t, original.SortValue)

		decoded, err := ParseCursor(original.String())
		require.NoError(t, err)
		require.Equal(t, original, decoded)
	})

	t.Run("nil cursor encodes to empty string", func(t *testing.T) {
		t.Parallel()
		var c *Cursor
		require.Empty(t, c.String())
	})
}

func TestParseCursor_Errors(t *testing.T) {
	t.Parallel()

	b64 := func(s string) string {
		return base64.URLEncoding.EncodeToString([]byte(s))
	}

	tests := []struct {
		name    string
		encoded string
	}{
		{"empty string", ""},
		{"invalid base64", "%%%not-base64%%%"},
		{"base64 of non-JSON", b64("not json at all")},
		{"missing cursor id", b64(`{"s":"whatever"}`)},
		{"invalid cursor id format", b64(`{"c":"zzz"}`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cursor, err := ParseCursor(tt.encoded)
			require.ErrorIs(t, err, ErrInvalidCursor)
			require.Nil(t, cursor)
		})
	}
}

func TestCursorJSONRoundTrip(t *testing.T) {
	t.Parallel()

	t.Run("marshal produces quoted token, unmarshal restores cursor", func(t *testing.T) {
		t.Parallel()
		original := MustNewCursor(validObjectID)

		data, err := json.Marshal(original)
		require.NoError(t, err)

		var quoted string
		require.NoError(t, json.Unmarshal(data, &quoted))
		require.Equal(t, original.String(), quoted)

		var decoded Cursor
		require.NoError(t, json.Unmarshal(data, &decoded))
		require.Equal(t, *original, decoded)
	})

	t.Run("marshal nil cursor yields null", func(t *testing.T) {
		t.Parallel()
		var c *Cursor
		data, err := c.MarshalJSON()
		require.NoError(t, err)
		require.JSONEq(t, "null", string(data))
	})

	t.Run("unmarshal invalid token fails", func(t *testing.T) {
		t.Parallel()
		var decoded Cursor
		err := json.Unmarshal([]byte(`"%%%not-a-cursor%%%"`), &decoded)
		require.ErrorIs(t, err, ErrInvalidCursor)
	})

	t.Run("unmarshal non-string JSON fails", func(t *testing.T) {
		t.Parallel()
		var decoded Cursor
		require.Error(t, json.Unmarshal([]byte(`123`), &decoded))
	})
}

func TestCursorEncode_TokenLengthBoundary(t *testing.T) {
	t.Parallel()

	// Base JSON for {"c":"<24 hex>","sv":""} with non-empty SortValue is 39 + len(SortValue) bytes.
	// MaxCursorTokenLength (16384) base64 bytes hold exactly 12288 raw JSON bytes.
	const maxRawJSON = MaxCursorTokenLength / 4 * 3
	base := MustNewCursor(validObjectID)
	base.SortValue = "x"
	type cursorAlias Cursor
	sampleJSON, err := json.Marshal((*cursorAlias)(base))
	require.NoError(t, err)
	exactSortValueLen := maxRawJSON - (len(sampleJSON) - 1)

	t.Run("largest accepted token equals MaxCursorTokenLength", func(t *testing.T) {
		t.Parallel()
		c := MustNewCursor(validObjectID)
		c.SortValue = strings.Repeat("a", exactSortValueLen)

		rawJSON, marshalErr := json.Marshal((*cursorAlias)(c))
		require.NoError(t, marshalErr)
		require.Equal(t, maxRawJSON, len(rawJSON))

		encoded, encodeErr := c.Encode()
		require.NoError(t, encodeErr)
		require.Len(t, encoded, MaxCursorTokenLength)
		require.Equal(t, encoded, c.String())

		jsonBytes, jsonErr := json.Marshal(c)
		require.NoError(t, jsonErr)
		var quoted string
		require.NoError(t, json.Unmarshal(jsonBytes, &quoted))
		require.Equal(t, encoded, quoted)

		decoded, parseErr := ParseCursor(encoded)
		require.NoError(t, parseErr)
		require.Equal(t, c, decoded)
	})

	t.Run("one byte over raw JSON limit exceeds MaxCursorTokenLength", func(t *testing.T) {
		t.Parallel()
		c := MustNewCursor(validObjectID)
		c.SortValue = strings.Repeat("a", exactSortValueLen+1)

		encoded, encodeErr := c.Encode()
		require.ErrorIs(t, encodeErr, ErrCursorTooLarge)
		require.Empty(t, encoded)
		require.Empty(t, c.String())

		_, jsonErr := json.Marshal(c)
		require.ErrorIs(t, jsonErr, ErrCursorTooLarge)

		rawJSON, marshalErr := json.Marshal((*cursorAlias)(c))
		require.NoError(t, marshalErr)
		rawToken := base64.URLEncoding.EncodeToString(rawJSON)
		require.Greater(t, len(rawToken), MaxCursorTokenLength)
		_, parseErr := ParseCursor(rawToken)
		require.ErrorIs(t, parseErr, ErrInvalidCursor)
	})

	t.Run("decode rejects exactly MaxCursorTokenLength plus one", func(t *testing.T) {
		t.Parallel()
		oversized := strings.Repeat("A", MaxCursorTokenLength+1)
		_, parseErr := ParseCursor(oversized)
		require.ErrorIs(t, parseErr, ErrInvalidCursor)
	})

	t.Run("nil and invalid CursorId fail Encode and String stays empty", func(t *testing.T) {
		t.Parallel()
		var nilCursor *Cursor
		_, encodeErr := nilCursor.Encode()
		require.ErrorIs(t, encodeErr, ErrInvalidCursor)
		require.Empty(t, nilCursor.String())

		for _, id := range []string{"", "not-an-object-id"} {
			bad := &Cursor{CursorId: id}
			_, badErr := bad.Encode()
			require.ErrorIs(t, badErr, ErrInvalidCursor)
			require.Empty(t, bad.String())
			_, jsonErr := json.Marshal(bad)
			require.ErrorIs(t, jsonErr, ErrInvalidCursor)
		}
	})
}

func TestCursorEncode_AcceptedByParseCursor(t *testing.T) {
	t.Parallel()

	cases := []*Cursor{
		nil,
		{CursorId: ""},
		{CursorId: "bad"},
		MustNewCursor(validObjectID),
		{CursorId: validObjectID, Sort: "\x00", CursorIdField: "a\x1fb", Checksum: "cs", SortValue: "\x86"},
		{CursorId: validObjectID, SortValue: strings.Repeat("\x00", 2046)}, // ~16380+ after \u0000 and base64
		{CursorId: validObjectID, SortValue: strings.Repeat("\x00", 2050)}, // over MaxCursorTokenLength
		{CursorId: validObjectID, SortValue: strings.Repeat("x", 12249)},   // exact boundary
		{CursorId: validObjectID, SortValue: strings.Repeat("x", 12250)},   // over boundary
	}

	for _, c := range cases {
		encoded, err := c.Encode()
		if err == nil {
			require.LessOrEqual(t, len(encoded), MaxCursorTokenLength)
			decoded, parseErr := ParseCursor(encoded)
			require.NoError(t, parseErr, "encoded token must be accepted by ParseCursor")
			require.Equal(t, c.CursorId, decoded.CursorId)
		}
		if s := c.String(); s != "" {
			require.LessOrEqual(t, len(s), MaxCursorTokenLength)
			decoded, parseErr := ParseCursor(s)
			require.NoError(t, parseErr, "String() token must be accepted by ParseCursor")
			require.Equal(t, c.CursorId, decoded.CursorId)
		}
	}
}

func requireCursorTooLargeStatus(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, ErrCursorTooLarge)

	convert := errstatus.ServerUnaryInterceptor(errstatus.WithFinalizer(errstatus.DefaultFinalizerWithDomain("example.com")))
	_, converted := convert(t.Context(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) {
		return nil, fmt.Errorf("list private collection: %w", err)
	})
	st := status.Convert(converted)
	require.Equal(t, codes.FailedPrecondition, st.Code())
	require.Equal(t, "cursor token too large", st.Message())
	details := st.Details()
	require.Len(t, details, 1)
	info, ok := details[0].(*errdetails.ErrorInfo)
	require.True(t, ok, "got detail %T, want ErrorInfo", details[0])
	require.Equal(t, "CURSOR_TOO_LARGE", info.GetReason())
	require.Equal(t, "example.com", info.GetDomain())
}

func TestListCursor_OversizedBoundary(t *testing.T) {
	t.Parallel()

	first, second := bson.NewObjectID(), bson.NewObjectID()
	// The signed payload fits the enlarged signer limit, while its final
	// envelope exceeds the Mongo token limit.
	longName := strings.Repeat("a", 10000)
	batch := bson.A{bson.M{"items": bson.A{
		bson.M{"cursor_id": first, "name": longName},
		bson.M{"cursor_id": second, "name": "z"},
	}}}

	t.Run("unsigned stateless returns ErrCursorTooLarge", func(t *testing.T) {
		t.Parallel()
		res, err := ListCursor[bson.M](t.Context(), mockReadCollection(t, nil, batch),
			WithListCursorSort("name"),
			WithListCursorLimit(1),
		)
		requireCursorTooLargeStatus(t, err)
		require.Nil(t, res)
	})

	t.Run("signed stateless default codec returns ErrCursorTooLarge", func(t *testing.T) {
		t.Parallel()
		res, err := ListCursor[bson.M](t.Context(), mockReadCollection(t, nil, batch),
			WithListCursorSigner(newCursorSigner(t, 1)),
			WithListCursorSort("name"),
			WithListCursorLimit(1),
		)
		requireCursorTooLargeStatus(t, err)
		require.ErrorIs(t, err, pagetoken.ErrPayloadTooLarge)
		require.Nil(t, res)
	})

	t.Run("signed stateless large payload codec returns ErrCursorTooLarge", func(t *testing.T) {
		t.Parallel()
		signer := newCursorSigner(t, 1, pagetoken.WithMaxPayloadLength(MaxCursorTokenLength))
		res, err := ListCursor[bson.M](t.Context(), mockReadCollection(t, nil, batch),
			WithListCursorSigner(signer),
			WithListCursorSort("name"),
			WithListCursorLimit(1),
		)
		requireCursorTooLargeStatus(t, err)
		require.NotErrorIs(t, err, pagetoken.ErrPayloadTooLarge)
		require.Nil(t, res)
	})

	t.Run("ListCursorSeq yields ErrCursorTooLarge and stops", func(t *testing.T) {
		t.Parallel()
		var yielded int
		var lastErr error
		for _, err := range ListCursorSeq[bson.M](t.Context(), mockReadCollection(t, nil, batch),
			WithListCursorSort("name"),
			WithListCursorLimit(1),
		) {
			yielded++
			lastErr = err
		}
		require.Equal(t, 1, yielded)
		requireCursorTooLargeStatus(t, lastErr)
	})

	t.Run("stateful storage succeeds on large sort value", func(t *testing.T) {
		t.Parallel()
		storage := newFakeCursorStorage()
		coll := mockReadCollection(t, nil, batch, bson.A{bson.M{"items": bson.A{
			bson.M{"cursor_id": second, "name": "z"},
		}}})
		opts := []ListCursorOption{
			WithListCursorStorage(storage),
			WithListCursorSort("name"),
			WithListCursorLimit(1),
		}
		res, err := ListCursor[bson.M](t.Context(), coll, opts...)
		require.NoError(t, err)
		require.NotNil(t, res.NextCursor)
		require.True(t, isULID(*res.NextCursor))

		next, err := ListCursor[bson.M](t.Context(), coll, append(opts, WithListCursorCursor(res.NextCursor))...)
		require.NoError(t, err)
		require.Len(t, next.Items, 1)
		require.Nil(t, next.NextCursor)
	})
}
