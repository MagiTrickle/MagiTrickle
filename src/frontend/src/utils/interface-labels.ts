import type { InterfaceInfo } from "../types";

export function toInterfaceOption({ id, friendlyId }: InterfaceInfo) {
  return {
    value: id,
    label: id,
    description: friendlyId && friendlyId !== id ? friendlyId : undefined,
  };
}
