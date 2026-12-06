// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"github.com/paps-jp/pinion/internal/proto"
)

// Wire format (proto/pinion/raft/v1/raft.proto).

// EncodeConfig encodes a membership.
func EncodeConfig(c Config) []byte {
	e := proto.NewEncoder(64)
	for _, v := range c.Voters {
		e.String(1, v)
	}
	for _, l := range c.Learners {
		e.String(2, l)
	}
	return e.Bytes()
}

// DecodeConfig decodes a membership.
func DecodeConfig(b []byte) (Config, error) {
	var c Config
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			c.Voters = append(c.Voters, f.String())
		case 2:
			c.Learners = append(c.Learners, f.String())
		}
		return nil
	})
	return c, err
}

func encodeEntry(e *proto.Encoder, en Entry) {
	e.Uint64(1, en.Index)
	e.Uint64(2, en.Term)
	e.Uint64(3, uint64(en.Type))
	e.BytesField(4, en.Data)
}

// EncodeEntry encodes one log entry (also the record format of the log file).
func EncodeEntry(en Entry) []byte {
	e := proto.NewEncoder(len(en.Data) + 24)
	encodeEntry(e, en)
	return e.Bytes()
}

// DecodeEntry decodes one log entry.
func DecodeEntry(b []byte) (Entry, error) {
	var en Entry
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			en.Index = f.U
		case 2:
			en.Term = f.U
		case 3:
			en.Type = EntryType(f.U)
		case 4:
			en.Data = append([]byte(nil), f.B...)
		}
		return nil
	})
	return en, err
}

// EncodeSnapshot encodes a snapshot.
func EncodeSnapshot(s *Snapshot) []byte {
	e := proto.NewEncoder(len(s.Data) + 64)
	e.Uint64(1, s.Index)
	e.Uint64(2, s.Term)
	e.BytesAlways(3, EncodeConfig(s.Config))
	e.BytesField(4, s.Data)
	return e.Bytes()
}

// DecodeSnapshot decodes a snapshot.
func DecodeSnapshot(b []byte) (*Snapshot, error) {
	s := &Snapshot{}
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			s.Index = f.U
		case 2:
			s.Term = f.U
		case 3:
			c, err := DecodeConfig(f.B)
			if err != nil {
				return err
			}
			s.Config = c
		case 4:
			s.Data = append([]byte(nil), f.B...)
		}
		return nil
	})
	return s, err
}

// EncodeMessage encodes a message for the transport.
func EncodeMessage(m Message) []byte {
	e := proto.NewEncoder(64)
	e.Uint64(1, uint64(m.Type))
	e.String(2, m.From)
	e.String(3, m.To)
	e.Uint64(4, m.Term)
	e.Uint64(5, m.Index)
	e.Uint64(6, m.LogTerm)
	for _, en := range m.Entries {
		e.Message(7, func(sub *proto.Encoder) { encodeEntry(sub, en) })
	}
	e.Uint64(8, m.Commit)
	e.Bool(9, m.Reject)
	if m.Snapshot != nil {
		e.BytesAlways(10, EncodeSnapshot(m.Snapshot))
	}
	e.Bool(11, m.Transfer)
	return e.Bytes()
}

// DecodeMessage decodes a message.
func DecodeMessage(b []byte) (Message, error) {
	var m Message
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			m.Type = MsgType(f.U)
		case 2:
			m.From = f.String()
		case 3:
			m.To = f.String()
		case 4:
			m.Term = f.U
		case 5:
			m.Index = f.U
		case 6:
			m.LogTerm = f.U
		case 7:
			en, err := DecodeEntry(f.B)
			if err != nil {
				return err
			}
			m.Entries = append(m.Entries, en)
		case 8:
			m.Commit = f.U
		case 9:
			m.Reject = f.Bool()
		case 10:
			s, err := DecodeSnapshot(f.B)
			if err != nil {
				return err
			}
			m.Snapshot = s
		case 11:
			m.Transfer = f.Bool()
		}
		return nil
	})
	return m, err
}
