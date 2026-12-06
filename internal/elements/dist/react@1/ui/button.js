import { j as a } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { S as d } from "../chunks/index-BSvZTj9C.js";
import { c } from "../chunks/index-D29mdTf5.js";
import { r as u } from "../chunks/index-C_rwqks3.js";
import { cn as m } from "../lib/utils.js";
const f = c(
  "inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-md text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:size-4 [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "bg-primary text-primary-foreground shadow hover:bg-primary/90",
        destructive: "bg-destructive text-destructive-foreground shadow-sm hover:bg-destructive/90",
        outline: "border border-input bg-background shadow-sm hover:bg-accent hover:text-accent-foreground",
        secondary: "bg-secondary text-secondary-foreground shadow-sm hover:bg-secondary/80",
        ghost: "hover:bg-accent hover:text-accent-foreground",
        link: "text-primary underline-offset-4 hover:underline"
      },
      size: {
        default: "h-9 px-4 py-2",
        sm: "h-8 rounded-md px-3 text-xs",
        lg: "h-10 rounded-md px-8",
        icon: "h-9 w-9"
      }
    },
    defaultVariants: { variant: "default", size: "default" }
  }
), p = u.forwardRef(
  ({ className: e, variant: r, size: t, asChild: o = !1, ...n }, s) => {
    const i = o ? d : "button";
    return /* @__PURE__ */ a.jsx(i, { className: m(f({ variant: r, size: t, className: e })), ref: s, ...n });
  }
);
p.displayName = "Button";
export {
  p as Button,
  f as buttonVariants
};
