export interface Product {
  id: string;
  price: number;
}

export class Store {
  private items = new Map<string, Product>();

  add(product: Product): void {
    this.items.set(product.id, product);
  }

  total(): number {
    let sum = 0;
    for (const item of this.items.values()) {
      sum += item.price;
    }
    return sum;
  }
}

export function formatPrice(value: number): string {
  return `R$ ${value.toFixed(2)}`;
}
