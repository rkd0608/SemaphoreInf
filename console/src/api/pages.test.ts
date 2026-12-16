import {describe,it,expect} from "vitest";
import {z} from "zod";
import {collectPages} from "./pages";
import {createClient} from "./client";
const schema=z.object({rows:z.array(z.number()),next_cursor:z.string().optional()});
describe("complete authenticated list collection",()=>{
 it("collects every page including equal-position items",async()=>{let calls=0;const c=createClient(async(input)=>{calls++;const u=new URL(String(input),"https://fixture.test");return new Response(JSON.stringify({ok:true,data:u.searchParams.has("cursor")?{rows:[100]}:{rows:Array.from({length:100},(_,i)=>i),next_cursor:"opaque"}}),{status:200})});const rows=await collectPages(c,"/v1/orgs",schema,p=>p.rows,p=>p.next_cursor);expect(rows).toHaveLength(101);expect(new Set(rows).size).toBe(101);expect(calls).toBe(2)});
 it("rejects later failures and loops without returning partial data",async()=>{for(const loop of [false,true]){let calls=0;const c=createClient(async()=>{calls++;return new Response(JSON.stringify({ok:loop||calls===1,data:{rows:[1],next_cursor:"again"},error:"fixture later error"}),{status:loop||calls===1?200:500})});await expect(collectPages(c,"/v1/orgs",schema,p=>p.rows,p=>p.next_cursor)).rejects.toThrow();expect(calls).toBe(2)}});
});
