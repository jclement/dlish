// hls.js ships no types for its smaller build. It has the same class, without what dlish does not use.
declare module "hls.js/light" {
  export { default } from "hls.js";
}
