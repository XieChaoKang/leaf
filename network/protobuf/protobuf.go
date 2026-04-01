package protobuf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/golang/protobuf/proto"
	"leaf/chanrpc"
	"leaf/log"
	"leaf/network/actor"
	"math"
	"reflect"
)

// -------------------------
// | id | protobuf message |
// -------------------------
type Processor struct {
	littleEndian bool
	msgInfo      []*MsgInfo
	msgID        map[reflect.Type]uint16
	dispatch     *actor.Dispatcher
	defaultMode      actor.ConsumeMode
	defaultExtractor actor.PlayerIDExtractor
}

type MsgInfo struct {
	msgType       reflect.Type
	msgRouter     *chanrpc.Server
	msgHandler    MsgHandler
	msgRawHandler MsgHandler
	consumeMode   actor.ConsumeMode
	idExtractor   actor.PlayerIDExtractor
	hasActorRoute bool
}

type MsgHandler func([]interface{})

type MsgRaw struct {
	msgID      uint16
	msgRawData []byte
}

type RouteOptions struct {
	Router      *chanrpc.Server
	Handler     MsgHandler
	ConsumeMode actor.ConsumeMode
	IDExtractor actor.PlayerIDExtractor
}

func NewProcessor() *Processor {
	p := new(Processor)
	p.littleEndian = false
	p.msgID = make(map[reflect.Type]uint16)
	return p
}

// RegisterWithRoute registers message and binds route options in one call.
func (p *Processor) RegisterWithRoute(msg proto.Message, opts RouteOptions) uint16 {
	id := p.Register(msg)
	if opts.Router != nil {
		p.SetRouter(msg, opts.Router)
	}
	if opts.Handler != nil {
		p.SetHandler(msg, opts.Handler)
	}
	if opts.IDExtractor == nil {
		opts.IDExtractor = actor.DefaultPlayerIDExtractor
	}
	p.SetActorRoute(msg, opts.ConsumeMode, opts.IDExtractor)
	return id
}

// EnableActorRouting enables player-id shard routing.
func (p *Processor) EnableActorRouting(opts actor.Options) {
	p.dispatch = actor.NewDispatcher(opts)
	p.defaultMode = actor.ConsumeSync
	p.defaultExtractor = actor.DefaultPlayerIDExtractor
}

// SetDefaultActorRoute sets default consume mode and extractor for messages
// that do not explicitly call SetActorRoute.
func (p *Processor) SetDefaultActorRoute(mode actor.ConsumeMode, extractor actor.PlayerIDExtractor) {
	p.defaultMode = mode
	p.defaultExtractor = extractor
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetByteOrder(littleEndian bool) {
	p.littleEndian = littleEndian
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) Register(msg proto.Message) uint16 {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		log.Fatal("protobuf message pointer required")
	}
	if _, ok := p.msgID[msgType]; ok {
		log.Fatal("message %s is already registered", msgType)
	}
	if len(p.msgInfo) >= math.MaxUint16 {
		log.Fatal("too many protobuf messages (max = %v)", math.MaxUint16)
	}

	i := new(MsgInfo)
	i.msgType = msgType
	p.msgInfo = append(p.msgInfo, i)
	id := uint16(len(p.msgInfo) - 1)
	p.msgID[msgType] = id
	return id
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetRouter(msg proto.Message, msgRouter *chanrpc.Server) {
	msgType := reflect.TypeOf(msg)
	id, ok := p.msgID[msgType]
	if !ok {
		log.Fatal("message %s not registered", msgType)
	}

	p.msgInfo[id].msgRouter = msgRouter
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetHandler(msg proto.Message, msgHandler MsgHandler) {
	msgType := reflect.TypeOf(msg)
	id, ok := p.msgID[msgType]
	if !ok {
		log.Fatal("message %s not registered", msgType)
	}

	p.msgInfo[id].msgHandler = msgHandler
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetRawHandler(id uint16, msgRawHandler MsgHandler) {
	if id >= uint16(len(p.msgInfo)) {
		log.Fatal("message id %v not registered", id)
	}

	p.msgInfo[id].msgRawHandler = msgRawHandler
}

// SetActorRoute sets consume mode and player-id extractor for message routing.
func (p *Processor) SetActorRoute(msg proto.Message, mode actor.ConsumeMode, extractor actor.PlayerIDExtractor) {
	msgType := reflect.TypeOf(msg)
	id, ok := p.msgID[msgType]
	if !ok {
		log.Fatal("message %s not registered", msgType)
	}
	p.msgInfo[id].consumeMode = mode
	p.msgInfo[id].idExtractor = extractor
	p.msgInfo[id].hasActorRoute = true
}

// goroutine safe
func (p *Processor) Route(msg interface{}, userData interface{}) error {
	// raw
	if msgRaw, ok := msg.(MsgRaw); ok {
		if msgRaw.msgID >= uint16(len(p.msgInfo)) {
			return fmt.Errorf("message id %v not registered", msgRaw.msgID)
		}
		i := p.msgInfo[msgRaw.msgID]
		if i.msgRawHandler != nil {
			i.msgRawHandler([]interface{}{msgRaw.msgID, msgRaw.msgRawData, userData})
		}
		return nil
	}

	// protobuf
	msgType := reflect.TypeOf(msg)
	id, ok := p.msgID[msgType]
	if !ok {
		return fmt.Errorf("message %s not registered", msgType)
	}
	i := p.msgInfo[id]
	if i.msgHandler != nil {
		routed, err := p.routeByActor(i, msg, userData, func() {
			i.msgHandler([]interface{}{msg, userData})
		})
		if err != nil {
			return err
		}
		if !routed {
			i.msgHandler([]interface{}{msg, userData})
		}
	}
	if i.msgRouter != nil {
		routed, err := p.routeByActor(i, msg, userData, func() {
			if execErr := i.msgRouter.ExecByID(msgType, msg, userData); execErr != nil {
				log.Error("actor direct route exec failed: %v", execErr)
			}
		})
		if err != nil {
			return err
		}
		if !routed {
			i.msgRouter.Go(msgType, msg, userData)
		}
	}
	return nil
}

func (p *Processor) routeByActor(i *MsgInfo, msg interface{}, userData interface{}, task func()) (bool, error) {
	if p.dispatch == nil {
		return false, nil
	}
	extractor := i.idExtractor
	mode := p.defaultMode
	if i.hasActorRoute {
		mode = i.consumeMode
	}
	if extractor == nil {
		extractor = p.defaultExtractor
	}
	if extractor == nil {
		return false, nil
	}
	playerID, ok := extractor(msg, userData)
	if !ok {
		return false, nil
	}
	return true, p.dispatch.Dispatch(playerID, mode, task)
}

// goroutine safe
func (p *Processor) Unmarshal(data []byte) (interface{}, error) {
	if len(data) < 2 {
		return nil, errors.New("protobuf data too short")
	}

	// id
	var id uint16
	if p.littleEndian {
		id = binary.LittleEndian.Uint16(data)
	} else {
		id = binary.BigEndian.Uint16(data)
	}
	if id >= uint16(len(p.msgInfo)) {
		return nil, fmt.Errorf("message id %v not registered", id)
	}

	// msg
	i := p.msgInfo[id]
	if i.msgRawHandler != nil {
		return MsgRaw{id, data[2:]}, nil
	} else {
		msg := reflect.New(i.msgType.Elem()).Interface()
		return msg, proto.UnmarshalMerge(data[2:], msg.(proto.Message))
	}
}

// goroutine safe
func (p *Processor) Marshal(msg interface{}) ([][]byte, error) {
	msgType := reflect.TypeOf(msg)

	// id
	_id, ok := p.msgID[msgType]
	if !ok {
		err := fmt.Errorf("message %s not registered", msgType)
		return nil, err
	}

	id := make([]byte, 2)
	if p.littleEndian {
		binary.LittleEndian.PutUint16(id, _id)
	} else {
		binary.BigEndian.PutUint16(id, _id)
	}

	// data
	data, err := proto.Marshal(msg.(proto.Message))
	return [][]byte{id, data}, err
}

// goroutine safe
func (p *Processor) Range(f func(id uint16, t reflect.Type)) {
	for id, i := range p.msgInfo {
		f(uint16(id), i.msgType)
	}
}
