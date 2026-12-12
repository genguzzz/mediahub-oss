import{D as l,d as r,c,V as o,a as i,v as m,z as s,o as u,n as d}from"./index-oC6Y0xHS.js";/**
 * @license lucide-vue-next v0.577.0 - ISC
 *
 * This source code is licensed under the ISC license.
 * See the LICENSE file in the root directory of this source tree.
 */const f=l("arrow-down",[["path",{d:"M12 5v14",key:"s699le"}],["path",{d:"m19 12-7 7-7-7",key:"1idqje"}]]),v=["aria-valuenow","aria-valuemax"],h=r({__name:"Meter",props:{value:{},max:{},tone:{default:""},height:{default:6}},setup(e){const a=e,t=s(()=>a.max>0?Math.min(100,a.value/a.max*100):0),n=s(()=>a.tone||(t.value>=100?"bad":t.value>=90?"warn":""));return(p,x)=>(u(),c("div",{class:"meter",role:"meter","aria-valuenow":e.value,"aria-valuemin":0,"aria-valuemax":e.max,style:o({height:e.height+"px"})},[i("i",{class:m(n.value),style:o({width:t.value+"%"})},null,6)],12,v))}}),_=d(h,[["__scopeId","data-v-2ef63574"]]);export{f as A,_ as M};
