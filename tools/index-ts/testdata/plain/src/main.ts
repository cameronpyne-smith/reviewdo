import { makeCircles, paint, totalArea } from "./geometry";

const circles = makeCircles(3);
const totals = totalArea(circles);
console.log(totals.sum, paint(circles[0]));
