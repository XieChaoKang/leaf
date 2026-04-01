package json

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"leaf/chanrpc"
	"leaf/log"
	"leaf/network/actor"
	"leaf/util"
	"reflect"
)

type Processor struct {
	msgInfo   map[string]*MsgInfo
	secretKey string
	dispatch  *actor.Dispatcher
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
	msgID      string
	msgRawData json.RawMessage
}

type RouteOptions struct {
	Router      *chanrpc.Server
	Handler     MsgHandler
	ConsumeMode actor.ConsumeMode
	IDExtractor actor.PlayerIDExtractor
}

func NewProcessor() *Processor {
	p := new(Processor)
	p.msgInfo = make(map[string]*MsgInfo)
	return p
}

// RegisterWithRoute registers message and binds route options in one call.
func (p *Processor) RegisterWithRoute(msg interface{}, opts RouteOptions) string {
	msgID := p.Register(msg)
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
	return msgID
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
func (p *Processor) Register(msg interface{}) string {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		log.Fatal("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	if msgID == "" {
		log.Fatal("unnamed json message")
	}
	if _, ok := p.msgInfo[msgID]; ok {
		log.Fatal("message %v is already registered", msgID)
	}

	i := new(MsgInfo)
	i.msgType = msgType
	p.msgInfo[msgID] = i
	return msgID
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetRouter(msg interface{}, msgRouter *chanrpc.Server) {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		log.Fatal("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	i, ok := p.msgInfo[msgID]
	if !ok {
		log.Fatal("message %v not registered", msgID)
	}

	i.msgRouter = msgRouter
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetHandler(msg interface{}, msgHandler MsgHandler) {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		log.Fatal("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	i, ok := p.msgInfo[msgID]
	if !ok {
		log.Fatal("message %v not registered", msgID)
	}

	i.msgHandler = msgHandler
}

// It's dangerous to call the method on routing or marshaling (unmarshaling)
func (p *Processor) SetRawHandler(msgID string, msgRawHandler MsgHandler) {
	i, ok := p.msgInfo[msgID]
	if !ok {
		log.Fatal("message %v not registered", msgID)
	}

	i.msgRawHandler = msgRawHandler
}

// SetActorRoute sets consume mode and player-id extractor for message routing.
func (p *Processor) SetActorRoute(msg interface{}, mode actor.ConsumeMode, extractor actor.PlayerIDExtractor) {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		log.Fatal("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	i, ok := p.msgInfo[msgID]
	if !ok {
		log.Fatal("message %v not registered", msgID)
	}
	i.consumeMode = mode
	i.idExtractor = extractor
	i.hasActorRoute = true
}

// SecretKey will be used to encrypt and decrypt request data by AES if it's be set
func (p *Processor) SetSecretKey(secretKey string) {
	if p.secretKey == "" {
		p.secretKey = secretKey
	}
}

// goroutine safe
func (p *Processor) Route(msg interface{}, userData interface{}) error {
	// raw
	if msgRaw, ok := msg.(MsgRaw); ok {
		i, ok := p.msgInfo[msgRaw.msgID]
		if !ok {
			return fmt.Errorf("message %v not registered", msgRaw.msgID)
		}
		if i.msgRawHandler != nil {
			i.msgRawHandler([]interface{}{msgRaw.msgID, msgRaw.msgRawData, userData})
		}
		return nil
	}

	// json
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		return errors.New("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	i, ok := p.msgInfo[msgID]
	if !ok {
		return fmt.Errorf("message %v not registered", msgID)
	}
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
	ctx := util.NewTraceIDContext(context.Background(), util.MustUUID())
	if i.msgRouter != nil {
		routed, err := p.routeByActor(i, msg, userData, func() {
			if execErr := i.msgRouter.ExecByID(msgType, msg, userData, ctx); execErr != nil {
				log.Error("actor direct route exec failed: %v", execErr)
			}
		})
		if err != nil {
			return err
		}
		if !routed {
			i.msgRouter.Go(msgType, msg, userData, ctx)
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
	if p.secretKey != "" {
		byts, _ := util.AESDecryptCBC(string(data), p.secretKey, p.secretKey)
		data = []byte(byts)
	}
	var m map[string]json.RawMessage
	err := json.Unmarshal(data, &m)
	if err != nil {
		return nil, err
	}
	if len(m) != 1 {
		return nil, errors.New("invalid json data")
	}

	for msgID, data := range m {
		i, ok := p.msgInfo[msgID]
		if !ok {
			return nil, fmt.Errorf("message %v not registered", msgID)
		}

		// msg
		if i.msgRawHandler != nil {
			return MsgRaw{msgID, data}, nil
		} else {
			msg := reflect.New(i.msgType.Elem()).Interface()
			return msg, json.Unmarshal(data, msg)
		}
	}

	panic("bug")
}

// goroutine safe
func (p *Processor) Marshal(msg interface{}) ([][]byte, error) {
	msgType := reflect.TypeOf(msg)
	if msgType == nil || msgType.Kind() != reflect.Ptr {
		return nil, errors.New("json message pointer required")
	}
	msgID := msgType.Elem().Name()
	if _, ok := p.msgInfo[msgID]; !ok {
		return nil, fmt.Errorf("message %v not registered", msgID)
	}

	// data
	m := map[string]interface{}{msgID: msg}
	data, err := json.Marshal(m)
	if p.secretKey != "" {
		byts, _ := util.AESEncryptCBC(string(data), p.secretKey, p.secretKey)
		data = []byte(byts)
	}
	return [][]byte{data}, err
}
