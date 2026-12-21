package protocol

// Minimal protobuf wire codec for the two envelope messages the gateway
// speaks. Field numbers come from the FileDescriptorProtos the web client
// ships (noise_transport.proto / noise_envelope.proto), as documented by
// the muse-cli project (MIT). Only the fields we use are modelled.

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// --- wire primitives ---

func appendVarint(b []byte, v uint64) []byte {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	return append(b, tmp[:n]...)
}

func appendTag(b []byte, field, wire int) []byte {
	return appendVarint(b, uint64(field<<3|wire))
}

func appendInt64Field(b []byte, field int, v int64) []byte {
	b = appendTag(b, field, 0)
	return appendVarint(b, uint64(v))
}

func appendUint32Field(b []byte, field int, v uint32) []byte {
	b = appendTag(b, field, 0)
	return appendVarint(b, uint64(v))
}

func appendBoolField(b []byte, field int, v bool) []byte {
	if !v {
		return b
	}
	b = appendTag(b, field, 0)
	return appendVarint(b, 1)
}

func appendBytesField(b []byte, field int, v []byte) []byte {
	b = appendTag(b, field, 2)
	b = appendVarint(b, uint64(len(v)))
	return append(b, v...)
}

func appendStringField(b []byte, field int, v string) []byte {
	if v == "" {
		return b
	}
	return appendBytesField(b, field, []byte(v))
}

type wireField struct {
	num  int
	wire int
	uval uint64 // wire 0
	bval []byte // wire 2
}

func parseWire(data []byte) ([]wireField, error) {
	var out []wireField
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			return nil, errors.New("bad varint tag")
		}
		data = data[n:]
		f := wireField{num: int(tag >> 3), wire: int(tag & 7)}
		switch f.wire {
		case 0:
			v, n := binary.Uvarint(data)
			if n <= 0 {
				return nil, errors.New("bad varint value")
			}
			f.uval = v
			data = data[n:]
		case 2:
			l, n := binary.Uvarint(data)
			if n <= 0 || l > uint64(len(data)-n) {
				return nil, errors.New("bad length-delimited field")
			}
			data = data[n:]
			f.bval = data[:l]
			data = data[l:]
		case 1:
			if len(data) < 8 {
				return nil, errors.New("truncated 64-bit field")
			}
			data = data[8:]
		case 5:
			if len(data) < 4 {
				return nil, errors.New("truncated 32-bit field")
			}
			data = data[4:]
		default:
			return nil, fmt.Errorf("unsupported wire type %d", f.wire)
		}
		out = append(out, f)
	}
	return out, nil
}

// --- NoiseTransportFrame (ingress_rev_proxy) ---
// 1: chunk_id int64, 2: chunk_index uint32, 3: total_chunks uint32, 4: payload bytes

type transportFrame struct {
	chunkID     int64
	chunkIndex  uint32
	totalChunks uint32
	payload     []byte
}

func (f transportFrame) marshal() []byte {
	var b []byte
	b = appendInt64Field(b, 1, f.chunkID)
	b = appendUint32Field(b, 2, f.chunkIndex)
	b = appendUint32Field(b, 3, f.totalChunks)
	b = appendBytesField(b, 4, f.payload)
	return b
}

func parseTransportFrame(data []byte) (transportFrame, error) {
	var f transportFrame
	fields, err := parseWire(data)
	if err != nil {
		return f, err
	}
	for _, fld := range fields {
		switch fld.num {
		case 1:
			f.chunkID = int64(fld.uval)
		case 2:
			f.chunkIndex = uint32(fld.uval)
		case 3:
			f.totalChunks = uint32(fld.uval)
		case 4:
			f.payload = fld.bval
		}
	}
	return f, nil
}

// --- hatch.noise envelope ---
// ServiceRequest  { 1: service enum, 2: payload bytes }
// ServiceResponse { 1: payload bytes }
// ServiceFrame    { 1: stream_id int64, oneof kind { 2: request, 3: response,
//                   4: body_chunk, 5: reset } }
// Header          { 1: key, 2: value }
// ApplicationRequest  { 1: verb, 2: path, 3: headers, 4: body, 5: end_body }
// ApplicationResponse { 1: status int32, 2: headers, 3: body, 4: end_body }
// BodyChunk { 1: data, 2: end_body }
// Reset     { 1: code enum, 2: reason }

const (
	serviceDaemon   = 0
	serviceSentinel = 1
	serviceVault    = 2
	serviceAuthd    = 3
)

type Header struct {
	Key   string
	Value string
}

func (h Header) marshal() []byte {
	var b []byte
	b = appendStringField(b, 1, h.Key)
	b = appendStringField(b, 2, h.Value)
	return b
}

type AppRequest struct {
	Verb    string
	Path    string
	Headers []Header
	Body    []byte
	EndBody bool
}

func (r AppRequest) marshal() []byte {
	var b []byte
	b = appendStringField(b, 1, r.Verb)
	b = appendStringField(b, 2, r.Path)
	for _, h := range r.Headers {
		b = appendBytesField(b, 3, h.marshal())
	}
	if len(r.Body) > 0 {
		b = appendBytesField(b, 4, r.Body)
	}
	b = appendBoolField(b, 5, r.EndBody)
	return b
}

type AppResponse struct {
	Status  int32
	Headers []Header
	Body    []byte
	EndBody bool
}

type BodyChunk struct {
	Data    []byte
	EndBody bool
}

type ResetMsg struct {
	Code   uint64
	Reason string
}

type ServiceFrame struct {
	StreamID int64
	Request  *AppRequest
	Response *AppResponse
	Chunk    *BodyChunk
	Reset    *ResetMsg
}

func (f ServiceFrame) marshal() []byte {
	var b []byte
	b = appendInt64Field(b, 1, f.StreamID)
	if f.Request != nil {
		b = appendBytesField(b, 2, f.Request.marshal())
	}
	return b
}

func parseHeader(data []byte) Header {
	var h Header
	fields, err := parseWire(data)
	if err != nil {
		return h
	}
	for _, fld := range fields {
		switch fld.num {
		case 1:
			h.Key = string(fld.bval)
		case 2:
			h.Value = string(fld.bval)
		}
	}
	return h
}

func parseServiceFrame(data []byte) (ServiceFrame, error) {
	var f ServiceFrame
	fields, err := parseWire(data)
	if err != nil {
		return f, err
	}
	for _, fld := range fields {
		switch fld.num {
		case 1:
			f.StreamID = int64(fld.uval)
		case 3:
			resp := &AppResponse{}
			sub, err := parseWire(fld.bval)
			if err != nil {
				return f, err
			}
			for _, s := range sub {
				switch s.num {
				case 1:
					resp.Status = int32(s.uval)
				case 2:
					resp.Headers = append(resp.Headers, parseHeader(s.bval))
				case 3:
					resp.Body = s.bval
				case 4:
					resp.EndBody = s.uval != 0
				}
			}
			f.Response = resp
		case 4:
			c := &BodyChunk{}
			sub, err := parseWire(fld.bval)
			if err != nil {
				return f, err
			}
			for _, s := range sub {
				switch s.num {
				case 1:
					c.Data = s.bval
				case 2:
					c.EndBody = s.uval != 0
				}
			}
			f.Chunk = c
		case 5:
			r := &ResetMsg{}
			sub, err := parseWire(fld.bval)
			if err != nil {
				return f, err
			}
			for _, s := range sub {
				switch s.num {
				case 1:
					r.Code = s.uval
				case 2:
					r.Reason = string(s.bval)
				}
			}
			f.Reset = r
		}
	}
	return f, nil
}

func marshalServiceRequest(service int, frameBytes []byte) []byte {
	var b []byte
	if service != 0 {
		b = appendUint32Field(b, 1, uint32(service))
	}
	b = appendBytesField(b, 2, frameBytes)
	return b
}

// parseServiceResponse unwraps ServiceResponse{payload} -> ServiceFrame bytes.
func parseServiceResponse(data []byte) ([]byte, error) {
	fields, err := parseWire(data)
	if err != nil {
		return nil, err
	}
	for _, fld := range fields {
		if fld.num == 1 {
			return fld.bval, nil
		}
	}
	return nil, errors.New("ServiceResponse without payload")
}
