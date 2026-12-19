# The image tag must match @playwright/test in package.json.
FROM mcr.microsoft.com/playwright:v1.66.1-noble
WORKDIR /e2e
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
CMD ["npx", "playwright", "test"]
