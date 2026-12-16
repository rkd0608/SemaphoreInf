import assert from "node:assert/strict";
import {test} from "node:test";
import {AgentConnection,connectAgent,ProtocolError,ReceiveOverflowError,RECEIVE_LIMITS} from "../src/index.ts";
import type {Transport,Welcome} from "../src/index.ts";
import {WELCOME} from "./webrtc_fakes.ts";
function fixture(){let code=0;const transport:Transport={open:true,send(){},close(c){code=c??1000;},onmessage:undefined,onclose:undefined};return {transport,conn:new AgentConnection(transport,WELCOME as unknown as Welcome),code:()=>code};}
const frame=(n=0,pad="")=>JSON.stringify({type:"command.ack",server_seq:n,payload:{pad}});
test("absent and slow consumers fail explicitly at frame and byte limits",async()=>{
 for(const mode of ["count","bytes","frame"]){const f=fixture();
 if(mode==="count")for(let i=0;i<=RECEIVE_LIMITS.frames;i++)f.transport.onmessage?.(frame(i));
 if(mode==="bytes")for(let i=0;i<25;i++)f.transport.onmessage?.(frame(i,"x".repeat(200000)));
 if(mode==="frame")f.transport.onmessage?.("x".repeat(RECEIVE_LIMITS.frameBytes+1));
 assert.equal(f.code(),1009);await assert.rejects(f.conn.recv(),ReceiveOverflowError);
 }
 const f=fixture();for(let i=0;i<1000;i++){f.transport.onmessage?.(frame(i));const got=await f.conn.recv();assert.equal((got as {server_seq:number}).server_seq,i)}assert.equal(f.code(),0);
});
test("pending readers are bounded and reject together on overflow",async()=>{const f=fixture();const reads=Array.from({length:RECEIVE_LIMITS.readers+1},()=>f.conn.recv());const settled=await Promise.allSettled(reads);assert.ok(settled.every(r=>r.status==="rejected"&&r.reason instanceof ReceiveOverflowError));assert.equal(f.code(),1009);});
test("plaintext remote grants refuse before socket construction",async()=>{let made=0;class NeverSocket{constructor(){made++;throw new Error("socket reached")}}
 for(const url of ["ws://remote.example/agent","ws://localhost.evil/agent","wss://user:password@remote.example/agent"]){await assert.rejects(connectAgent(url,{grant:"dummy",WebSocket:NeverSocket as never}),ProtocolError)}assert.equal(made,0);
 for(const url of ["wss://remote.example/agent","ws://127.0.0.1/agent","ws://[::1]/agent","ws://localhost/agent"]){await assert.rejects(connectAgent(url,{grant:"dummy",WebSocket:NeverSocket as never}),/socket reached/)}
 await assert.rejects(connectAgent("ws://remote.example/agent",{WebSocket:NeverSocket as never}),/socket reached/);assert.equal(made,5);
});
